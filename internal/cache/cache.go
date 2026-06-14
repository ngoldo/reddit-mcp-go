// Package cache implements the in-memory, byte-bounded, adaptive-TTL LRU
// response cache from .spec/cache-safemode.md §1.
//
// Hand-rolled with stdlib only: LRU ordering uses container/list + map (the
// list front is the least-recently-used entry).
//
// Contract highlights (see the spec for the authoritative wording):
//   - Key: the FULL request URL (base URL + path + query). No normalization.
//   - Value: body text + HTTP status only. Headers/statusText are NOT cached.
//   - Only successful (2xx) GET responses are stored — enforced by the caller
//     (reddit.Client.makeRequest), not here.
//   - Lazy expiry only: no background sweeper. Expired entries keep occupying
//     the byte budget until Get-touched (deleted there) or LRU-evicted.
//   - Expiry is INCLUSIVE: now >= expiresAt is expired.
//   - A single body with bytes > MaxBytes is never cached (silent no-op);
//     a body exactly equal to MaxBytes IS cached.
//   - Byte accounting counts UTF-8 body bytes only (Go: len(body)).
//   - Get on a live entry re-orders it to most-recently-used WITHOUT
//     refreshing its TTL.
package cache

import (
	"container/list"
	"regexp"
	"sync"
	"time"
)

// Verbatim TTL patterns from .spec/cache-safemode.md §1.4, evaluated in
// order (first match wins). All are unanchored substring matches against
// the full URL.
var (
	reVolatile      = regexp.MustCompile(`/(hot|new|rising)\.json`)
	reTopContro     = regexp.MustCompile(`/(top|controversial)\.json`)
	reSearch        = regexp.MustCompile(`/search\.json`)
	reAbout         = regexp.MustCompile(`/about\.json`)
	reCommentThread = regexp.MustCompile(`/comments/`)
)

// Adaptive TTL tiers (.spec/cache-safemode.md §1.4).
const (
	// TTLVolatile applies to hot/new/rising listings.
	TTLVolatile = 60 * time.Second
	// TTLStable applies to top/controversial listings, search, and about.
	TTLStable = 300 * time.Second
	// TTLComments applies to post comment threads (/comments/<id>...).
	TTLComments = 60 * time.Second
	// TTLDefault applies to everything else.
	TTLDefault = 120 * time.Second
)

// CachedResponse is the value returned on a cache hit.
type CachedResponse struct {
	Body   string
	Status int
}

// Options configures a ResponseCache.
type Options struct {
	// MaxBytes is the total byte budget across all cached bodies.
	MaxBytes int64
	// Now is an injectable clock for tests; nil means time.Now.
	Now func() time.Time
}

// entry is a single cached response. expiresAt is absolute; bytes is the
// UTF-8 byte length of body (len(body)).
type entry struct {
	key       string
	body      string
	status    int
	expiresAt time.Time
	bytes     int64
}

// ResponseCache is a byte-bounded LRU with per-URL adaptive TTLs.
// Safe for concurrent use.
type ResponseCache struct {
	maxBytes int64
	now      func() time.Time

	mu sync.Mutex
	// ll orders entries by recency: Front() is the least-recently-used
	// entry; Back() is the MRU.
	ll *list.List // of *entry
	// index maps URL -> the entry's list element.
	index        map[string]*list.Element
	currentBytes int64
}

// New constructs an empty ResponseCache.
func New(opts Options) *ResponseCache {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &ResponseCache{
		maxBytes: opts.MaxBytes,
		now:      now,
		ll:       list.New(),
		index:    make(map[string]*list.Element),
	}
}

// TTLFor returns the adaptive TTL for a full URL, applying the verbatim
// regex rules from .spec/cache-safemode.md §1.4 IN ORDER (first match wins):
//
//  1. `/\/(hot|new|rising)\.json/`                                  → TTLVolatile (60s)
//  2. `/\/(top|controversial)\.json/` OR `/\/search\.json/`
//     OR `/\/about\.json/`                                          → TTLStable (300s)
//  3. `/\/comments\//`  (note the trailing slash — thread URLs only;
//     /user/x/comments.json does NOT match and falls to default)    → TTLComments (60s)
//  4. default                                                       → TTLDefault (120s)
//
// Patterns are unanchored substring matches against the FULL URL
// (scheme/host/query included).
func TTLFor(url string) time.Duration {
	if reVolatile.MatchString(url) {
		return TTLVolatile
	}
	if reTopContro.MatchString(url) || reSearch.MatchString(url) || reAbout.MatchString(url) {
		return TTLStable
	}
	if reCommentThread.MatchString(url) {
		return TTLComments
	}
	return TTLDefault
}

// Get returns the cached response for url and whether it was a (live) hit.
//
// Behavior (.spec/cache-safemode.md §1.5): miss → ok=false. Expired
// (now >= expiresAt) → delete the entry, release its bytes, ok=false.
// Hit → move the entry to the MRU position (TTL unchanged) and return
// its body+status.
func (c *ResponseCache) Get(url string) (CachedResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.index[url]
	if !ok {
		return CachedResponse{}, false
	}
	ent := elem.Value.(*entry)
	if !c.now().Before(ent.expiresAt) { // now >= expiresAt: expired (inclusive)
		c.removeElement(elem)
		return CachedResponse{}, false
	}
	// Mark as most-recently-used. TTL is NOT refreshed.
	c.ll.MoveToBack(elem)
	return CachedResponse{Body: ent.body, Status: ent.status}, true
}

// Set stores a response body for url (.spec/cache-safemode.md §1.6):
//
//   - bytes = len(body); if bytes > MaxBytes, do nothing (oversize rule).
//   - If url already exists, remove the old entry first (releasing bytes).
//   - Insert at the MRU position with expiresAt = now + TTLFor(url).
//   - Then evict LRU entries (list front) while currentBytes > MaxBytes.
//     Eviction ignores expiry; currentBytes == MaxBytes is within budget.
func (c *ResponseCache) Set(url string, body string, status int) {
	bytes := int64(len(body))
	// A single oversized body is simply not cached (strictly greater-than:
	// a body exactly equal to MaxBytes IS cached).
	if bytes > c.maxBytes {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if existing, ok := c.index[url]; ok {
		c.removeElement(existing)
	}

	ent := &entry{
		key:       url,
		body:      body,
		status:    status,
		expiresAt: c.now().Add(TTLFor(url)),
		bytes:     bytes,
	}
	c.index[url] = c.ll.PushBack(ent)
	c.currentBytes += bytes

	c.evictUntilWithinBudget()
}

// CurrentBytes reports the live byte budget consumption (for tests/metrics).
func (c *ResponseCache) CurrentBytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.currentBytes
}

// removeElement unlinks an entry from both the list and the index and
// releases its byte budget. Callers must hold c.mu.
func (c *ResponseCache) removeElement(elem *list.Element) {
	ent := elem.Value.(*entry)
	c.ll.Remove(elem)
	delete(c.index, ent.key)
	c.currentBytes -= ent.bytes
}

// evictUntilWithinBudget removes entries from the list front (LRU) while
// strictly over budget. Eviction ignores expiry; currentBytes == MaxBytes
// is within budget. Callers must hold c.mu.
func (c *ResponseCache) evictUntilWithinBudget() {
	for c.currentBytes > c.maxBytes {
		oldest := c.ll.Front()
		if oldest == nil {
			return
		}
		c.removeElement(oldest)
	}
}
