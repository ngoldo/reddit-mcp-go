package safemode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ngoldo/reddit-mcp-go/internal/config"
)

// Verbatim guard error strings (.spec/cache-safemode.md §2.3).
const (
	wantCrossSubMsg = "Cross-subreddit duplicate detected. Reddit's Responsible Builder Policy prohibits posting identical or substantially similar content across multiple subreddits. Please create unique content for each subreddit."
	wantDupMsg      = "Duplicate content detected. Reddit's spam filter may ban your account for posting identical content. Please modify your content and try again."
)

func standardCfg() config.SafeModeConfig {
	return config.SafeModeConfig{
		Enabled:         true,
		Mode:            config.SafeModeStandard,
		WriteDelay:      2000 * time.Millisecond,
		DuplicateCheck:  true,
		MaxRecentHashes: 10,
	}
}

func TestHashContent(t *testing.T) {
	sha := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"plain lowercase", "hello world", sha("hello world")},
		{"trimmed and lowered", "  Hello World \n", sha("hello world")},
		{"all caps", "HELLO WORLD", sha("hello world")},
		{"empty", "", sha("")},
		{"whitespace only", " \t\n ", sha("")},
		{"interior whitespace preserved", "a  B", sha("a  b")},
		// Pinned constant so the helper above can't mask a regression.
		{"pinned digest", "hello world", "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HashContent(tt.input); got != tt.want {
				t.Errorf("HashContent(%q) = %s, want %s", tt.input, got, tt.want)
			}
		})
	}
}

func TestCheckDuplicateContent_ErrorMessages(t *testing.T) {
	t.Run("plain duplicate verbatim", func(t *testing.T) {
		g := NewGuard(standardCfg())
		g.RecordWrite("some content", "golang") // committed by a prior successful write
		err := g.CheckDuplicateContent("some content", "golang")
		if !errors.Is(err, ErrDuplicateContent) {
			t.Fatalf("got %v, want ErrDuplicateContent", err)
		}
		if err.Error() != wantDupMsg {
			t.Errorf("message = %q, want %q", err.Error(), wantDupMsg)
		}
	})

	t.Run("cross-subreddit verbatim", func(t *testing.T) {
		g := NewGuard(standardCfg())
		g.RecordWrite("some content", "golang")
		err := g.CheckDuplicateContent("some content", "rust")
		if !errors.Is(err, ErrCrossSubredditDuplicate) {
			t.Fatalf("got %v, want ErrCrossSubredditDuplicate", err)
		}
		if err.Error() != wantCrossSubMsg {
			t.Errorf("message = %q, want %q", err.Error(), wantCrossSubMsg)
		}
	})
}

func TestCheckDuplicateContent_Branches(t *testing.T) {
	type call struct {
		content   string
		subreddit string
	}
	tests := []struct {
		name    string
		cfg     config.SafeModeConfig
		prior   []call
		check   call
		wantErr error
	}{
		{
			name:    "different content passes",
			cfg:     standardCfg(),
			prior:   []call{{"alpha", "golang"}},
			check:   call{"beta", "golang"},
			wantErr: nil,
		},
		{
			name:    "same subreddit duplicate",
			cfg:     standardCfg(),
			prior:   []call{{"alpha", "golang"}},
			check:   call{"alpha", "golang"},
			wantErr: ErrDuplicateContent,
		},
		{
			name:    "different subreddit duplicate is cross-subreddit",
			cfg:     standardCfg(),
			prior:   []call{{"alpha", "golang"}},
			check:   call{"alpha", "rust"},
			wantErr: ErrCrossSubredditDuplicate,
		},
		{
			name:    "no subreddit arg on check stays plain duplicate",
			cfg:     standardCfg(),
			prior:   []call{{"alpha", "golang"}},
			check:   call{"alpha", ""},
			wantErr: ErrDuplicateContent,
		},
		{
			name:    "prior record without subreddit stays plain duplicate",
			cfg:     standardCfg(),
			prior:   []call{{"alpha", ""}}, // reply/edit records subreddit ""
			check:   call{"alpha", "golang"},
			wantErr: ErrDuplicateContent,
		},
		{
			name:    "normalization collision: trim+lower",
			cfg:     standardCfg(),
			prior:   []call{{"  ALPHA  ", "golang"}},
			check:   call{"alpha", "golang"},
			wantErr: ErrDuplicateContent,
		},
		{
			name: "safe mode disabled is a no-op",
			cfg: config.SafeModeConfig{
				Enabled: false, Mode: config.SafeModeOff,
				WriteDelay: 0, DuplicateCheck: false, MaxRecentHashes: 10,
			},
			prior:   []call{{"alpha", "golang"}},
			check:   call{"alpha", "golang"},
			wantErr: nil,
		},
		{
			name: "duplicate check disabled is a no-op even when enabled",
			cfg: config.SafeModeConfig{
				Enabled: true, Mode: config.SafeModeStandard,
				WriteDelay: 2000 * time.Millisecond, DuplicateCheck: false, MaxRecentHashes: 10,
			},
			prior:   []call{{"alpha", "golang"}},
			check:   call{"alpha", "golang"},
			wantErr: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGuard(tt.cfg)
			for _, p := range tt.prior {
				// Seed the window the way the client does: a record is only
				// committed after a successful write (decisions §5).
				g.RecordWrite(p.content, p.subreddit)
			}
			err := g.CheckDuplicateContent(tt.check.content, tt.check.subreddit)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("got %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestRecordWrite_WindowTruncation(t *testing.T) {
	cfg := standardCfg()
	cfg.MaxRecentHashes = 3
	g := NewGuard(cfg)

	// Fill past the cap: window keeps only the LAST 3 (slice(-3) semantics).
	for _, c := range []string{"a", "b", "c", "d"} {
		g.RecordWrite(c, "sub")
	}
	if n := len(g.records); n != 3 {
		t.Fatalf("window length = %d, want 3", n)
	}

	// "a" was evicted, so it passes the check again.
	if err := g.CheckDuplicateContent("a", "sub"); err != nil {
		t.Errorf("evicted content rejected: %v", err)
	}
	// Re-recording "a" evicts "b" (window is now [c, d, a]).
	g.RecordWrite("a", "sub")
	if err := g.CheckDuplicateContent("b", "sub"); err != nil {
		t.Errorf("evicted content rejected: %v", err)
	}
	// "d" must still be in the window.
	if err := g.CheckDuplicateContent("d", "sub"); !errors.Is(err, ErrDuplicateContent) {
		t.Errorf("recent content not detected as duplicate: %v", err)
	}
	if n := len(g.records); n != 3 {
		t.Errorf("window length = %d, want 3", n)
	}
}

func TestCheckDuplicateContent_CheckDoesNotCommit(t *testing.T) {
	// decisions.md §5 (record-on-success): the CHECK never records — repeated
	// checks of the same content all pass until RecordWrite commits the hash
	// after a successful API call, so failed writes don't poison the window.
	g := NewGuard(standardCfg())
	for i := 0; i < 3; i++ {
		if err := g.CheckDuplicateContent("alpha", "golang"); err != nil {
			t.Fatalf("check %d: unexpected error %v (check must not commit)", i, err)
		}
	}
	if len(g.records) != 0 {
		t.Fatalf("records = %d, want 0 (check must not commit the hash)", len(g.records))
	}
}

func TestRecordWrite_CommitsHashAndStampsLastWrite(t *testing.T) {
	// decisions.md §5: RecordWrite (called by the client only after a 2xx
	// response) commits the dedup hash AND stamps the rate-limit clock.
	f := newFakeGuard(standardCfg())
	f.g.RecordWrite("alpha", "golang")

	if len(f.g.records) != 1 {
		t.Fatalf("records = %d, want 1", len(f.g.records))
	}
	if f.g.records[0].hash != HashContent("alpha") || f.g.records[0].subreddit != "golang" {
		t.Errorf("record = %+v, want hash of %q in %q", f.g.records[0], "alpha", "golang")
	}
	if !f.g.lastWrite.Equal(f.cur) {
		t.Errorf("lastWrite = %v, want %v", f.g.lastWrite, f.cur)
	}
	if err := f.g.CheckDuplicateContent("alpha", "golang"); !errors.Is(err, ErrDuplicateContent) {
		t.Errorf("recorded content not detected as duplicate: %v", err)
	}

	t.Run("disabled guard records nothing", func(t *testing.T) {
		g := NewGuard(config.SafeModeConfig{Enabled: false, Mode: config.SafeModeOff, MaxRecentHashes: 10})
		g.RecordWrite("alpha", "golang")
		if len(g.records) != 0 || !g.lastWrite.IsZero() {
			t.Errorf("disabled guard committed state: records=%d lastWrite=%v", len(g.records), g.lastWrite)
		}
	})

	t.Run("duplicate-check disabled still stamps lastWrite", func(t *testing.T) {
		cfg := standardCfg()
		cfg.DuplicateCheck = false
		f := newFakeGuard(cfg)
		f.g.RecordWrite("alpha", "golang")
		if len(f.g.records) != 0 {
			t.Errorf("records = %d, want 0 (duplicate check disabled)", len(f.g.records))
		}
		if !f.g.lastWrite.Equal(f.cur) {
			t.Errorf("lastWrite = %v, want %v", f.g.lastWrite, f.cur)
		}
	})
}

// fakeGuard wires injectable clock, sleeper and log writer into a Guard.
type fakeGuard struct {
	g     *Guard
	cur   time.Time
	slept []time.Duration
	log   bytes.Buffer
}

func newFakeGuard(cfg config.SafeModeConfig) *fakeGuard {
	f := &fakeGuard{cur: time.Unix(1_000_000, 0)}
	f.g = NewGuard(cfg)
	f.g.now = func() time.Time { return f.cur }
	f.g.sleep = func(_ context.Context, d time.Duration) error {
		f.slept = append(f.slept, d)
		f.cur = f.cur.Add(d) // sleeping advances the fake clock
		return nil
	}
	f.g.logw = &f.log
	return f
}

func TestEnforceWriteRateLimit(t *testing.T) {
	t.Run("disabled mode is a no-op", func(t *testing.T) {
		cfg := config.SafeModeConfig{Enabled: false, Mode: config.SafeModeOff, WriteDelay: 0, DuplicateCheck: false, MaxRecentHashes: 10}
		f := newFakeGuard(cfg)
		f.g.lastWrite = f.cur // even a recent write must not trigger a wait
		if err := f.g.EnforceWriteRateLimit(context.Background()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(f.slept) != 0 || f.log.Len() != 0 {
			t.Errorf("disabled guard slept %v / logged %q", f.slept, f.log.String())
		}
	})

	t.Run("zero delay is a no-op even when enabled", func(t *testing.T) {
		cfg := standardCfg()
		cfg.WriteDelay = 0
		f := newFakeGuard(cfg)
		f.g.lastWrite = f.cur
		if err := f.g.EnforceWriteRateLimit(context.Background()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(f.slept) != 0 {
			t.Errorf("slept %v, want none", f.slept)
		}
	})

	t.Run("first write never waits and never stamps (decisions §5)", func(t *testing.T) {
		f := newFakeGuard(standardCfg())
		if err := f.g.EnforceWriteRateLimit(context.Background()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(f.slept) != 0 {
			t.Errorf("first write slept %v, want none", f.slept)
		}
		if !f.g.lastWrite.IsZero() {
			t.Errorf("lastWrite = %v, want zero (only RecordWrite stamps)", f.g.lastWrite)
		}
	})

	t.Run("write within the window sleeps the remainder and logs", func(t *testing.T) {
		f := newFakeGuard(standardCfg()) // 2000ms delay
		f.g.RecordWrite("seed", "")      // previous SUCCESSFUL write stamps the clock
		f.cur = f.cur.Add(500 * time.Millisecond)

		if err := f.g.EnforceWriteRateLimit(context.Background()); err != nil {
			t.Fatalf("second write: %v", err)
		}
		if want := []time.Duration{1500 * time.Millisecond}; len(f.slept) != 1 || f.slept[0] != want[0] {
			t.Errorf("slept %v, want %v", f.slept, want)
		}
		wantLog := "[SafeMode] Rate limit: waiting 1500ms before write operation\n"
		if f.log.String() != wantLog {
			t.Errorf("log = %q, want %q", f.log.String(), wantLog)
		}
		// decisions §5: enforce never stamps — the stamp stays at the
		// RecordWrite instant until the next successful write commits.
		if !f.g.lastWrite.Equal(f.cur.Add(-2000 * time.Millisecond)) {
			t.Errorf("lastWrite = %v, want the RecordWrite stamp", f.g.lastWrite)
		}
	})

	t.Run("write after the window passes without sleeping", func(t *testing.T) {
		f := newFakeGuard(standardCfg())
		f.g.RecordWrite("seed", "")
		f.cur = f.cur.Add(2001 * time.Millisecond)
		if err := f.g.EnforceWriteRateLimit(context.Background()); err != nil {
			t.Fatalf("second write: %v", err)
		}
		if len(f.slept) != 0 {
			t.Errorf("slept %v, want none", f.slept)
		}
	})

	t.Run("failed write does not delay the next attempt (decisions §5)", func(t *testing.T) {
		f := newFakeGuard(standardCfg())
		// Attempt 1 passes the guard but the API call fails → no RecordWrite.
		if err := f.g.EnforceWriteRateLimit(context.Background()); err != nil {
			t.Fatalf("first attempt: %v", err)
		}
		f.cur = f.cur.Add(100 * time.Millisecond)
		// Attempt 2 must not wait: the failed attempt never stamped the clock.
		if err := f.g.EnforceWriteRateLimit(context.Background()); err != nil {
			t.Fatalf("second attempt: %v", err)
		}
		if len(f.slept) != 0 {
			t.Errorf("slept %v after a failed write, want none", f.slept)
		}
	})

	t.Run("context cancellation propagates", func(t *testing.T) {
		f := newFakeGuard(standardCfg())
		f.g.RecordWrite("seed", "")
		stamped := f.g.lastWrite
		f.g.sleep = func(ctx context.Context, _ time.Duration) error { return context.Canceled }
		f.cur = f.cur.Add(100 * time.Millisecond)

		err := f.g.EnforceWriteRateLimit(context.Background())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
		if !f.g.lastWrite.Equal(stamped) {
			t.Errorf("lastWrite changed on cancelled wait: %v, want %v", f.g.lastWrite, stamped)
		}
	})

	t.Run("real sleeper honors an already-cancelled context", func(t *testing.T) {
		g := NewGuard(standardCfg()) // nil sleep → context-aware default
		g.lastWrite = time.Now()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var buf bytes.Buffer
		g.logw = &buf
		if err := g.EnforceWriteRateLimit(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("got %v, want context.Canceled", err)
		}
	})
}

func TestAppendBotDisclosure(t *testing.T) {
	footer := "\n\n---\n^(I am a bot)"
	tests := []struct {
		name       string
		content    string
		disclosure config.BotDisclosureConfig
		want       string
	}{
		{
			name:       "disabled returns content unchanged",
			content:    "Content",
			disclosure: config.BotDisclosureConfig{Enabled: false, Footer: footer},
			want:       "Content",
		},
		{
			name:       "empty footer disables even when enabled",
			content:    "Content",
			disclosure: config.BotDisclosureConfig{Enabled: true, Footer: ""},
			want:       "Content",
		},
		{
			name:       "enabled appends with no extra separator",
			content:    "Content",
			disclosure: config.BotDisclosureConfig{Enabled: true, Footer: footer},
			want:       "Content" + footer,
		},
		{
			name:       "default footer with emoji appends verbatim",
			content:    "Hello",
			disclosure: config.BotDisclosureConfig{Enabled: true, Footer: config.DefaultBotFooter},
			want:       "Hello" + config.DefaultBotFooter,
		},
		{
			name:       "no stacking when content already ends with the footer",
			content:    "Content" + footer,
			disclosure: config.BotDisclosureConfig{Enabled: true, Footer: footer},
			want:       "Content" + footer,
		},
		{
			name:       "footer mid-content still appends",
			content:    "A" + footer + "B",
			disclosure: config.BotDisclosureConfig{Enabled: true, Footer: footer},
			want:       "A" + footer + "B" + footer,
		},
		{
			name:       "empty content gets just the footer",
			content:    "",
			disclosure: config.BotDisclosureConfig{Enabled: true, Footer: footer},
			want:       footer,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := AppendBotDisclosure(tt.content, tt.disclosure); got != tt.want {
				t.Errorf("AppendBotDisclosure(%q) = %q, want %q", tt.content, got, tt.want)
			}
		})
	}

	t.Run("idempotent across repeated edits", func(t *testing.T) {
		d := config.BotDisclosureConfig{Enabled: true, Footer: config.DefaultBotFooter}
		once := AppendBotDisclosure("Edited text", d)
		twice := AppendBotDisclosure(once, d)
		if once != twice {
			t.Errorf("footer stacked: %q vs %q", once, twice)
		}
	})
}

func TestGuard_ConcurrentUse(t *testing.T) {
	cfg := standardCfg()
	cfg.MaxRecentHashes = 5
	g := NewGuard(cfg)
	g.sleep = func(context.Context, time.Duration) error { return nil }
	var nul bytes.Buffer
	g.logw = &nul

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			content := fmt.Sprintf("content-%d", i)
			_ = g.EnforceWriteRateLimit(context.Background())
			if err := g.CheckDuplicateContent(content, "sub"); err == nil {
				g.RecordWrite(content, "sub") // simulate the post-success commit
			}
		}(i)
	}
	wg.Wait()

	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.records) != cfg.MaxRecentHashes {
		t.Errorf("window length = %d, want %d", len(g.records), cfg.MaxRecentHashes)
	}
	if g.lastWrite.IsZero() {
		t.Errorf("lastWrite never stamped")
	}
}
