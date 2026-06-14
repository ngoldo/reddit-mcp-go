package cache

import (
	"testing"
	"time"
)

// fakeClock is the injectable clock the spec requires for expiry tests.
type fakeClock struct {
	t time.Time
}

func (f *fakeClock) now() time.Time { return f.t }

func (f *fakeClock) advance(d time.Duration) { f.t = f.t.Add(d) }

func newTestCache(maxBytes int64) (*ResponseCache, *fakeClock) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	return New(Options{MaxBytes: maxBytes, Now: clk.now}), clk
}

// TTLFor expectations, including the /user/x/comments.json subtlety pinned in
// .spec/cache-safemode.md §1.4.
func TestTTLFor(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want time.Duration
	}{
		// Bucket 1: volatile listings → 60s
		{"hot listing", "https://oauth.reddit.com/r/programming/hot.json?limit=10", TTLVolatile},
		{"new listing", "https://oauth.reddit.com/r/programming/new.json?limit=10", TTLVolatile},
		{"rising listing", "https://oauth.reddit.com/r/programming/rising.json?limit=10", TTLVolatile},
		// Bucket 2: stable listings, search, about → 300s
		{"top listing", "https://oauth.reddit.com/r/programming/top.json?t=week", TTLStable},
		{"controversial listing", "https://oauth.reddit.com/r/programming/controversial.json?t=week", TTLStable},
		{"search", "https://oauth.reddit.com/search.json?q=foo", TTLStable},
		{"subreddit about", "https://oauth.reddit.com/r/programming/about.json", TTLStable},
		{"user about", "https://oauth.reddit.com/user/spez/about.json", TTLStable},
		// Bucket 3: comment threads → 60s (requires the slash after "comments")
		{"comment thread", "https://oauth.reddit.com/r/programming/comments/abc123.json", TTLComments},
		// Bucket 4: default → 120s
		{"api info", "https://oauth.reddit.com/api/info.json?id=t3_abc", TTLDefault},
		{"user comment listing not a thread", "https://oauth.reddit.com/user/spez/comments.json", TTLDefault},
		{"popular subreddits", "https://oauth.reddit.com/subreddits/popular.json", TTLDefault},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TTLFor(tt.url); got != tt.want {
				t.Errorf("TTLFor(%q) = %v, want %v", tt.url, got, tt.want)
			}
		})
	}
}

func TestGetColdMiss(t *testing.T) {
	c, _ := newTestCache(1_000_000)
	if _, ok := c.Get("https://oauth.reddit.com/r/programming/hot.json"); ok {
		t.Fatal("expected cold miss, got hit")
	}
}

// Exercises the +59s hit / +61s miss expiry boundaries (60s volatile-listing TTL).
func TestGetExpiry(t *testing.T) {
	url := "https://oauth.reddit.com/r/programming/hot.json?limit=10"

	t.Run("hit at +59s returns body and status exactly", func(t *testing.T) {
		c, clk := newTestCache(1_000_000)
		c.Set(url, `{"ok":true}`, 200)
		clk.advance(59 * time.Second)
		got, ok := c.Get(url)
		if !ok {
			t.Fatal("expected hit at +59s, got miss")
		}
		if got.Body != `{"ok":true}` || got.Status != 200 {
			t.Errorf("got %+v, want {Body:%q Status:200}", got, `{"ok":true}`)
		}
	})

	t.Run("miss at +61s (expired) and bytes released", func(t *testing.T) {
		c, clk := newTestCache(1_000_000)
		c.Set(url, `{"ok":true}`, 200)
		clk.advance(61 * time.Second)
		if _, ok := c.Get(url); ok {
			t.Fatal("expected miss at +61s, got hit")
		}
		if got := c.CurrentBytes(); got != 0 {
			t.Errorf("CurrentBytes after expired-entry reap = %d, want 0", got)
		}
	})

	t.Run("expiry is inclusive: miss at exactly +60s", func(t *testing.T) {
		c, clk := newTestCache(1_000_000)
		c.Set(url, `{"ok":true}`, 200)
		clk.advance(60 * time.Second)
		if _, ok := c.Get(url); ok {
			t.Fatal("expected miss at exactly +60s (now >= expiresAt), got hit")
		}
	})

	t.Run("get does not refresh TTL", func(t *testing.T) {
		c, clk := newTestCache(1_000_000)
		c.Set(url, `{"ok":true}`, 200)
		clk.advance(59 * time.Second)
		if _, ok := c.Get(url); !ok {
			t.Fatal("expected hit at +59s")
		}
		clk.advance(2 * time.Second) // +61s from Set; touch must NOT have extended it
		if _, ok := c.Get(url); ok {
			t.Fatal("expected miss at +61s despite earlier touch (TTL must not refresh)")
		}
	})
}

// 20-byte-budget LRU test: three 10-byte bodies keyed a,b,c;
// touching a via Get before inserting c makes b the LRU victim.
func TestLRUEvictionWithGetTouch(t *testing.T) {
	body := "0123456789" // 10 bytes
	c, _ := newTestCache(20)

	c.Set("a", body, 200)
	c.Set("b", body, 200)
	if got := c.CurrentBytes(); got != 20 {
		t.Fatalf("CurrentBytes = %d, want 20", got)
	}

	// Touch a: it becomes MRU, so b is now the LRU victim.
	if _, ok := c.Get("a"); !ok {
		t.Fatal("expected hit for a")
	}

	c.Set("c", body, 200) // 30 bytes > 20 → evict from LRU front (b)

	if _, ok := c.Get("b"); ok {
		t.Error("expected b to be evicted (LRU), got hit")
	}
	if _, ok := c.Get("a"); !ok {
		t.Error("expected a to survive (touched to MRU), got miss")
	}
	if _, ok := c.Get("c"); !ok {
		t.Error("expected c to survive (just inserted), got miss")
	}
	if got := c.CurrentBytes(); got != 20 {
		t.Errorf("CurrentBytes after eviction = %d, want 20", got)
	}
}

func TestEvictionWithoutTouchIsInsertionOrder(t *testing.T) {
	body := "0123456789" // 10 bytes
	c, _ := newTestCache(20)

	c.Set("a", body, 200)
	c.Set("b", body, 200)
	c.Set("c", body, 200) // no touches: a is the LRU victim

	if _, ok := c.Get("a"); ok {
		t.Error("expected a to be evicted (oldest insertion), got hit")
	}
	if _, ok := c.Get("b"); !ok {
		t.Error("expected b to survive, got miss")
	}
	if _, ok := c.Get("c"); !ok {
		t.Error("expected c to survive, got miss")
	}
}

// Replace semantics (§1.6): setting an existing key releases the old bytes
// first and reinserts at MRU with a fresh expiresAt.
func TestSetReplaceReleasesOldBytes(t *testing.T) {
	c, _ := newTestCache(100)
	c.Set("k", "0123456789", 200) // 10 bytes
	c.Set("k", "01234", 201)      // replaced: 5 bytes
	if got := c.CurrentBytes(); got != 5 {
		t.Errorf("CurrentBytes after replace = %d, want 5", got)
	}
	got, ok := c.Get("k")
	if !ok {
		t.Fatal("expected hit after replace")
	}
	if got.Body != "01234" || got.Status != 201 {
		t.Errorf("got %+v, want {Body:%q Status:201}", got, "01234")
	}
}

func TestReplaceMovesKeyToMRU(t *testing.T) {
	body := "0123456789" // 10 bytes
	c, _ := newTestCache(20)

	c.Set("a", body, 200)
	c.Set("b", body, 200)
	c.Set("a", body, 200) // replace: a moves to MRU, b becomes the LRU victim
	c.Set("c", body, 200) // over budget → evicts b

	if _, ok := c.Get("b"); ok {
		t.Error("expected b to be evicted after a's replace moved it to MRU")
	}
	if _, ok := c.Get("a"); !ok {
		t.Error("expected a to survive, got miss")
	}
}

// Added coverage per .spec/decisions.md §24: oversized-single-body rule
// (§1.6 — strictly greater-than is a silent no-op; exactly-equal IS cached).
func TestSetOversizedBody(t *testing.T) {
	t.Run("body strictly larger than budget is never cached", func(t *testing.T) {
		c, _ := newTestCache(10)
		c.Set("big", "0123456789a", 200) // 11 bytes > 10
		if _, ok := c.Get("big"); ok {
			t.Error("expected oversized body not to be cached")
		}
		if got := c.CurrentBytes(); got != 0 {
			t.Errorf("CurrentBytes = %d, want 0", got)
		}
	})

	t.Run("oversized set does not disturb existing entries", func(t *testing.T) {
		c, _ := newTestCache(10)
		c.Set("small", "01234", 200)     // 5 bytes
		c.Set("big", "0123456789a", 200) // 11 bytes → silent no-op
		if _, ok := c.Get("small"); !ok {
			t.Error("expected existing entry to survive an oversized Set")
		}
		if got := c.CurrentBytes(); got != 5 {
			t.Errorf("CurrentBytes = %d, want 5", got)
		}
	})

	t.Run("body exactly equal to budget is cached and evicts everything else", func(t *testing.T) {
		c, _ := newTestCache(10)
		c.Set("small", "01234", 200)    // 5 bytes
		c.Set("exact", "0123456789", 0) // exactly 10 bytes — cached
		if _, ok := c.Get("small"); ok {
			t.Error("expected small to be evicted by exact-budget body")
		}
		got, ok := c.Get("exact")
		if !ok {
			t.Fatal("expected exact-budget body to be cached")
		}
		if got.Body != "0123456789" {
			t.Errorf("Body = %q, want %q", got.Body, "0123456789")
		}
		if gotBytes := c.CurrentBytes(); gotBytes != 10 {
			t.Errorf("CurrentBytes = %d, want 10", gotBytes)
		}
	})
}

// Byte accounting is UTF-8 body bytes (len(body)), not rune count.
func TestByteAccountingIsUTF8Bytes(t *testing.T) {
	c, _ := newTestCache(100)
	body := "héllo🤖" // 2 + 4-byte rune content: len > rune count
	c.Set("k", body, 200)
	if got, want := c.CurrentBytes(), int64(len(body)); got != want {
		t.Errorf("CurrentBytes = %d, want %d (UTF-8 byte length)", got, want)
	}
}
