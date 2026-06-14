// Package safemode implements the spam-protection guards from
// .spec/cache-safemode.md §2 (inter-write rate limiting + duplicate-content
// detection) and the bot-disclosure footer helper from §3, as amended by
// .spec/decisions.md §5 (record-on-success) and §6 (no footer stacking).
//
// Ordering inside each guarded client write (createPost, replyToPost,
// editPost, and editComment via delegation — NOT deletes):
//
//	validateWriteAccess → EnforceWriteRateLimit → CheckDuplicateContent →
//	AppendBotDisclosure → HTTP call → (on success) RecordWrite
//
// Per decisions §5 the dedup hash and the lastWrite stamp are committed by
// RecordWrite only AFTER a successful API call, so failed writes never poison
// the duplicate window or the rate-limit clock.
//
// Concurrency caveat (inherent to decisions §5 record-on-success, accepted):
// two concurrent writers that both pass EnforceWriteRateLimit before either
// succeeds are not strictly spaced WriteDelay apart, because the stamp lands
// only on success. Sequential MCP request flows are strictly spaced; do NOT
// "fix" this by serializing writes or stamping up-front, as that would
// reintroduce failed-write poisoning.
//
// Deletes bypass this package entirely (credential validation only).
package safemode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ngoldo/reddit-mcp-go/internal/config"
)

// Verbatim guard error messages (.spec/cache-safemode.md §2.3).
var (
	// ErrCrossSubredditDuplicate fires when identical content is re-posted to
	// a DIFFERENT subreddit (only when a subreddit was passed AND the stored
	// record's subreddit is non-empty AND differs).
	ErrCrossSubredditDuplicate = errors.New("Cross-subreddit duplicate detected. Reddit's Responsible Builder Policy prohibits posting identical or substantially similar content across multiple subreddits. Please create unique content for each subreddit.")
	// ErrDuplicateContent fires for every other duplicate (same subreddit, no
	// subreddit argument, or the prior record had an empty subreddit).
	ErrDuplicateContent = errors.New("Duplicate content detected. Reddit's spam filter may ban your account for posting identical content. Please modify your content and try again.")
)

// contentRecord is one entry of the recent-content FIFO window.
// Timestamp is stored but never consulted (no time-based expiry).
type contentRecord struct {
	hash      string
	subreddit string
	timestamp time.Time
}

// Guard holds the per-process safe-mode state. One Guard per reddit.Client.
// Safe for concurrent use.
type Guard struct {
	cfg config.SafeModeConfig

	mu sync.Mutex
	// lastWrite is shared across ALL write kinds; zero value means "never".
	// It is stamped by RecordWrite after each SUCCESSFUL guarded write
	// (decisions §5) — failed API calls never advance the rate-limit clock.
	lastWrite time.Time
	// records is the FIFO duplicate window, capped to cfg.MaxRecentHashes
	// (keep the LAST N records after each append).
	records []contentRecord

	// Injectable for tests; nil means time.Now / context-aware sleep.
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
	// logw receives the "[SafeMode] Rate limit: ..." line; nil means os.Stderr.
	logw io.Writer
}

// NewGuard builds a Guard for the resolved safe-mode tier.
func NewGuard(cfg config.SafeModeConfig) *Guard {
	return &Guard{cfg: cfg, now: time.Now}
}

// clock returns the injected now func's time, or time.Now when nil.
func (g *Guard) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// doSleep delegates to the injected sleeper, or sleeps d honoring ctx
// cancellation (returning ctx.Err()) when nil.
func (g *Guard) doSleep(ctx context.Context, d time.Duration) error {
	if g.sleep != nil {
		return g.sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// logWriter returns the injected log writer, or os.Stderr when nil.
func (g *Guard) logWriter() io.Writer {
	if g.logw != nil {
		return g.logw
	}
	return os.Stderr
}

// EnforceWriteRateLimit spaces consecutive guarded writes at least
// cfg.WriteDelay apart (.spec/cache-safemode.md §2.2, as amended by
// decisions §5):
//
//   - No-op when !cfg.Enabled or cfg.WriteDelay <= 0.
//   - If now-lastWrite < WriteDelay, log to stderr
//     "[SafeMode] Rate limit: waiting <waitMs>ms before write operation"
//     and sleep the remainder (honoring ctx cancellation → ctx.Err()).
//   - lastWrite is NOT stamped here — the stamp is committed by RecordWrite
//     after the API call succeeds (decisions §5), so failed write attempts
//     never delay subsequent writes.
func (g *Guard) EnforceWriteRateLimit(ctx context.Context) error {
	if !g.cfg.Enabled || g.cfg.WriteDelay <= 0 {
		return nil
	}

	// Read the clock state and emit the log line under the lock (serialized
	// log writes); the sleep itself happens outside so a concurrent
	// RecordWrite from a finishing write is never blocked by a waiter.
	g.mu.Lock()
	elapsed := g.clock().Sub(g.lastWrite)
	var wait time.Duration
	if elapsed < g.cfg.WriteDelay {
		wait = g.cfg.WriteDelay - elapsed
		fmt.Fprintf(g.logWriter(), "[SafeMode] Rate limit: waiting %dms before write operation\n", wait.Milliseconds())
	}
	g.mu.Unlock()

	if wait > 0 {
		return g.doSleep(ctx, wait)
	}
	return nil
}

// CheckDuplicateContent rejects content whose hash is in the recent window
// (.spec/cache-safemode.md §2.3, as amended by decisions §5 — CHECK ONLY):
//
//   - No-op when !cfg.Enabled or !cfg.DuplicateCheck.
//   - hash = HashContent(content). On a window match:
//     ErrCrossSubredditDuplicate when subreddit != "" AND the stored record's
//     subreddit is non-empty AND differs; ErrDuplicateContent otherwise.
//   - On no match, returns nil WITHOUT recording. The record is committed by
//     RecordWrite after a successful API call (decisions §5), so failed
//     writes never poison the window.
//
// Callers pass subreddit = "" when there is no subreddit context
// (replies/edits) — the record stores "" while the cross-subreddit branch
// additionally requires the CALLER to have provided a subreddit. Implementers:
// createPost is the only call site that passes a non-empty subreddit, so
// `subreddit != ""` distinguishes a caller-provided subreddit from its absence.
func (g *Guard) CheckDuplicateContent(content, subreddit string) error {
	if !g.cfg.Enabled || !g.cfg.DuplicateCheck {
		return nil
	}

	hash := HashContent(content)

	g.mu.Lock()
	defer g.mu.Unlock()

	// First match wins (scan the oldest-first window, return on first hit).
	for _, rec := range g.records {
		if rec.hash != hash {
			continue
		}
		if subreddit != "" && rec.subreddit != "" && subreddit != rec.subreddit {
			return ErrCrossSubredditDuplicate
		}
		return ErrDuplicateContent
	}
	return nil
}

// RecordWrite commits a successful guarded write (decisions §5). The client
// calls it AFTER a 2xx API response (and a clean Reddit errors envelope) with
// the SAME content/subreddit arguments it passed to CheckDuplicateContent —
// the pre-footer content (decisions §6).
//
//   - No-op when !cfg.Enabled.
//   - Stamps lastWrite = now (the rate-limit clock for EnforceWriteRateLimit).
//   - When cfg.DuplicateCheck, appends {hash, subreddit, now} to the window
//     and truncates it to the last cfg.MaxRecentHashes records.
func (g *Guard) RecordWrite(content, subreddit string) {
	if !g.cfg.Enabled {
		return
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.lastWrite = g.clock()
	if !g.cfg.DuplicateCheck {
		return
	}
	g.records = append(g.records, contentRecord{hash: HashContent(content), subreddit: subreddit, timestamp: g.clock()})
	// Keep the LAST N records. A non-positive cap keeps everything, so only
	// truncate for a positive cap.
	if n := g.cfg.MaxRecentHashes; n > 0 && len(g.records) > n {
		g.records = append(g.records[:0:0], g.records[len(g.records)-n:]...)
	}
}

// HashContent returns the lowercase hex SHA-256 of
// strings.ToLower(strings.TrimSpace(content)): the content is trimmed and
// lowercased before hashing.
func HashContent(content string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(content))))
	return hex.EncodeToString(sum[:])
}

// AppendBotDisclosure appends the disclosure footer to content
// (.spec/cache-safemode.md §3.2): returns content unchanged when
// !disclosure.Enabled or disclosure.Footer == ""; otherwise content+footer
// (pure concatenation, no added separator — the default footer carries its
// own leading "\n\n---\n").
//
// Applied by the client to: self-post text (createPost with isSelf only —
// never link URLs, never titles), reply bodies (always), and edit text
// (always). Per decisions.md §6, the footer is NOT appended when content
// already ends with it, so repeated edits do not stack footers.
func AppendBotDisclosure(content string, disclosure config.BotDisclosureConfig) string {
	if !disclosure.Enabled || disclosure.Footer == "" {
		return content
	}
	if strings.HasSuffix(content, disclosure.Footer) {
		return content
	}
	return content + disclosure.Footer
}
