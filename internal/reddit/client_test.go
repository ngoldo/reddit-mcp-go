package reddit

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngoldo/reddit-mcp-go/internal/config"
)

// ---------------------------------------------------------------------------
// Test harness
// ---------------------------------------------------------------------------

// noopGuard replaces the safe-mode guard so client tests exercise the HTTP
// layer only (the real guard lives in internal/safemode and has its own
// tests).
type noopGuard struct{}

func (noopGuard) EnforceWriteRateLimit(context.Context) error { return nil }
func (noopGuard) CheckDuplicateContent(string, string) error  { return nil }
func (noopGuard) RecordWrite(string, string)                  {}

// recordedWrite is one captured spyGuard.RecordWrite call.
type recordedWrite struct {
	content   string
	subreddit string
}

// spyGuard records RecordWrite calls so tests can pin the decisions §5
// record-on-success wiring (commits only after a successful API response).
type spyGuard struct {
	noopGuard
	mu       sync.Mutex
	recorded []recordedWrite
}

func (g *spyGuard) RecordWrite(content, subreddit string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recorded = append(g.recorded, recordedWrite{content, subreddit})
}

func (g *spyGuard) writes() []recordedWrite {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]recordedWrite(nil), g.recorded...)
}

type recordedReq struct {
	Method string
	Path   string
	Query  url.Values
	Form   url.Values
	Header http.Header
}

type reqLog struct {
	mu   sync.Mutex
	reqs []recordedReq
}

func (l *reqLog) record(r *http.Request) recordedReq {
	_ = r.ParseForm()
	rec := recordedReq{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.Query(),
		Form:   r.PostForm,
		Header: r.Header.Clone(),
	}
	l.mu.Lock()
	l.reqs = append(l.reqs, rec)
	l.mu.Unlock()
	return rec
}

func (l *reqLog) count(path string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.reqs {
		if r.Path == path {
			n++
		}
	}
	return n
}

func (l *reqLog) last(path string) (recordedReq, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.reqs) - 1; i >= 0; i-- {
		if l.reqs[i].Path == path {
			return l.reqs[i], true
		}
	}
	return recordedReq{}, false
}

func autoCfg() *config.Config {
	return &config.Config{
		ClientID:       "cid",
		ClientSecret:   "csecret",
		HasCredentials: true,
		UserAgent:      "go:reddit-mcp-go-test:1.0 (by /u/tester)",
		AuthMode:       config.AuthModeAuto,
	}
}

func writeCfg() *config.Config {
	cfg := autoCfg()
	cfg.Username = "alice"
	cfg.Password = "hunter2"
	cfg.WriteCredsConfigured = true
	return cfg
}

func anonCfg() *config.Config {
	return &config.Config{
		UserAgent: "go:reddit-mcp-go-test:1.0 (by /u/tester)",
		AuthMode:  config.AuthModeAnonymous,
	}
}

// newTestClient wires a Client to an httptest server (base URL and token URL
// both pointed at it), with the safe-mode guard and disclosure footer
// stubbed out.
func newTestClient(t *testing.T, cfg *config.Config, handler http.HandlerFunc) (*Client, *reqLog) {
	t.Helper()
	log := &reqLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.record(r)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	c := New(cfg)
	c.baseURL = srv.URL
	c.tokenURL = srv.URL + tokenPath
	c.guard = noopGuard{}
	c.appendDisclosure = func(s string) string { return s }
	return c, log
}

const tokenPath = "/api/v1/access_token"

func writeTokenJSON(w http.ResponseWriter, token string, expiresIn float64) {
	fmt.Fprintf(w, `{"access_token":%q,"expires_in":%v}`, token, expiresIn)
}

// ---------------------------------------------------------------------------
// JSON fixtures
// ---------------------------------------------------------------------------

func listingJSON(children ...string) string {
	return `{"kind":"Listing","data":{"children":[` + strings.Join(children, ",") + `]}}`
}

func childJSON(kind, data string) string {
	return fmt.Sprintf(`{"kind":%q,"data":%s}`, kind, data)
}

func postData(id, title string) string {
	return fmt.Sprintf(`{
		"id":%q,"title":%q,"author":"someauthor","subreddit":"golang",
		"selftext":"the body","url":"https://www.reddit.com/r/golang/comments/%s/x/",
		"score":42,"upvote_ratio":0.97,"num_comments":7,"created_utc":1700000000,
		"over_18":false,"spoiler":false,"edited":false,"is_self":true,
		"link_flair_text":null,"permalink":"/r/golang/comments/%s/x/"
	}`, id, title, id, id)
}

func commentData(id, body, replies string) string {
	if replies == "" {
		replies = `""`
	}
	return fmt.Sprintf(`{
		"id":%q,"author":"author_%s","body":%q,"score":3,"controversiality":1,
		"subreddit":"golang","created_utc":1700000001,"edited":1700000999,
		"is_submitter":true,"permalink":"/r/golang/comments/abc/x/%s/",
		"parent_id":"t3_abc","replies":%s
	}`, id, id, body, id, replies)
}

// ---------------------------------------------------------------------------
// Construction
// ---------------------------------------------------------------------------

func TestNewBaseURLSelection(t *testing.T) {
	tests := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{"authenticated → oauth", &config.Config{AuthMode: config.AuthModeAuthenticated}, BaseURLOAuth},
		{"anonymous → public", &config.Config{AuthMode: config.AuthModeAnonymous}, BaseURLPublic},
		{"auto with creds → oauth", &config.Config{AuthMode: config.AuthModeAuto, HasCredentials: true}, BaseURLOAuth},
		{"auto without creds → public", &config.Config{AuthMode: config.AuthModeAuto}, BaseURLPublic},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := New(tt.cfg)
			if c.baseURL != tt.want {
				t.Errorf("baseURL = %q, want %q", c.baseURL, tt.want)
			}
		})
	}
}

func TestNewCacheOnlyWhenEnabled(t *testing.T) {
	off := New(&config.Config{AuthMode: config.AuthModeAnonymous})
	if off.cache != nil {
		t.Error("cache must be nil when disabled")
	}
	on := New(&config.Config{
		AuthMode: config.AuthModeAnonymous,
		Cache:    config.CacheConfig{Enabled: true, MaxBytes: 1024},
	})
	if on.cache == nil {
		t.Error("cache must be constructed when enabled")
	}
}

// ---------------------------------------------------------------------------
// Authentication
// ---------------------------------------------------------------------------

func TestAuthenticatePasswordGrant(t *testing.T) {
	cfg := writeCfg()
	c, log := newTestClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok-1", 3600)
		case "/user/bob/about.json":
			fmt.Fprint(w, `{"kind":"t2","data":{"name":"bob","id":"x1","comment_karma":10,"link_karma":20,"created_utc":1600000000}}`)
		default:
			http.NotFound(w, r)
		}
	})

	if _, err := c.GetUser(context.Background(), "bob"); err != nil {
		t.Fatalf("GetUser: %v", err)
	}

	tok, ok := log.last(tokenPath)
	if !ok {
		t.Fatal("token endpoint never called")
	}
	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("cid:csecret"))
	if got := tok.Header.Get("Authorization"); got != wantBasic {
		t.Errorf("token Authorization = %q, want %q", got, wantBasic)
	}
	if got := tok.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
		t.Errorf("token Content-Type = %q", got)
	}
	if got := tok.Header.Get("User-Agent"); got != cfg.UserAgent {
		t.Errorf("token User-Agent = %q, want %q (UA must be sent on the token request too)", got, cfg.UserAgent)
	}
	if got := tok.Form.Get("grant_type"); got != "password" {
		t.Errorf("grant_type = %q, want password", got)
	}
	if tok.Form.Get("username") != "alice" || tok.Form.Get("password") != "hunter2" {
		t.Errorf("user credentials not in form: %v", tok.Form)
	}

	data, _ := log.last("/user/bob/about.json")
	if got := data.Header.Get("Authorization"); got != "Bearer tok-1" {
		t.Errorf("data Authorization = %q, want Bearer tok-1", got)
	}
	if got := data.Header.Get("User-Agent"); got != cfg.UserAgent {
		t.Errorf("data User-Agent = %q, want %q", got, cfg.UserAgent)
	}
}

func TestAuthenticateClientCredentialsGrant(t *testing.T) {
	c, log := newTestClient(t, autoCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok-cc", 3600)
		default:
			fmt.Fprint(w, listingJSON())
		}
	})
	if _, err := c.GetTrendingSubreddits(context.Background(), 5); err != nil {
		t.Fatalf("GetTrendingSubreddits: %v", err)
	}
	tok, ok := log.last(tokenPath)
	if !ok {
		t.Fatal("token endpoint never called")
	}
	if got := tok.Form.Get("grant_type"); got != "client_credentials" {
		t.Errorf("grant_type = %q, want client_credentials", got)
	}
	if tok.Form.Has("username") || tok.Form.Has("password") {
		t.Errorf("client_credentials grant must not carry user creds: %v", tok.Form)
	}
}

func TestAnonymousModeSkipsAuth(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, listingJSON())
	})
	if err := c.CheckAuthentication(context.Background()); err != nil {
		t.Fatalf("CheckAuthentication in anonymous mode must succeed without network: %v", err)
	}
	if got := log.count(tokenPath); got != 0 {
		t.Errorf("token endpoint called %d times in anonymous mode, want 0", got)
	}
	if _, err := c.GetTrendingSubreddits(context.Background(), 5); err != nil {
		t.Fatalf("GetTrendingSubreddits: %v", err)
	}
	data, _ := log.last("/subreddits/popular.json")
	if got := data.Header.Get("Authorization"); got != "" {
		t.Errorf("anonymous request carried Authorization %q", got)
	}
	if got := log.count(tokenPath); got != 0 {
		t.Errorf("token endpoint called %d times after data request, want 0", got)
	}
}

func TestAutoModeWithoutCredentialsSkipsAuth(t *testing.T) {
	cfg := &config.Config{UserAgent: "ua", AuthMode: config.AuthModeAuto}
	c, log := newTestClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, listingJSON())
	})
	if err := c.CheckAuthentication(context.Background()); err != nil {
		t.Fatalf("CheckAuthentication (auto, no creds) must succeed without network: %v", err)
	}
	if _, err := c.GetTrendingSubreddits(context.Background(), 5); err != nil {
		t.Fatalf("GetTrendingSubreddits: %v", err)
	}
	if got := log.count(tokenPath); got != 0 {
		t.Errorf("token endpoint called %d times, want 0", got)
	}
}

func TestAuthenticatedModeWithoutCredentialsErrors(t *testing.T) {
	cfg := &config.Config{UserAgent: "ua", AuthMode: config.AuthModeAuthenticated}
	c, _ := newTestClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {})
	err := c.CheckAuthentication(context.Background())
	if err == nil || err.Error() != "Authenticated mode requires REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET" {
		t.Errorf("error = %v, want verbatim authenticated-mode message", err)
	}
}

func TestAuthenticationFailedMessage(t *testing.T) {
	c, _ := newTestClient(t, autoCfg(), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	})
	err := c.CheckAuthentication(context.Background())
	if err == nil || err.Error() != "Authentication failed: 401 Unauthorized" {
		t.Errorf("error = %v, want 'Authentication failed: 401 Unauthorized'", err)
	}
}

// Token reuse + the decisions §9 30-second early-refresh margin.
func TestTokenExpiryMargin(t *testing.T) {
	c, log := newTestClient(t, autoCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		default:
			fmt.Fprint(w, listingJSON())
		}
	})
	base := time.Now()
	current := base
	c.now = func() time.Time { return current }

	ctx := context.Background()
	if _, err := c.GetTrendingSubreddits(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if got := log.count(tokenPath); got != 1 {
		t.Fatalf("after first call: token requests = %d, want 1", got)
	}

	// 31s before expiry: token still valid (outside the 30s margin) — reused.
	current = base.Add(3600*time.Second - 31*time.Second)
	if _, err := c.GetTrendingSubreddits(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if got := log.count(tokenPath); got != 1 {
		t.Errorf("31s before expiry: token requests = %d, want 1 (reuse)", got)
	}

	// 29s before expiry: inside the margin — refreshed.
	current = base.Add(3600*time.Second - 29*time.Second)
	if _, err := c.GetTrendingSubreddits(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if got := log.count(tokenPath); got != 2 {
		t.Errorf("29s before expiry: token requests = %d, want 2 (early refresh)", got)
	}
}

// ---------------------------------------------------------------------------
// makeRequest: cache integration + 401 retry
// ---------------------------------------------------------------------------

func TestCacheHitMakesFewerHTTPCalls(t *testing.T) {
	cfg := autoCfg()
	cfg.Cache = config.CacheConfig{Enabled: true, MaxBytes: 1 << 20}
	c, log := newTestClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/r/golang/hot.json":
			fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	first, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := log.count("/r/golang/hot.json"); got != 1 {
		t.Errorf("data endpoint hit %d times for two identical calls, want 1 (cache hit)", got)
	}
	if got := log.count(tokenPath); got != 1 {
		t.Errorf("token endpoint hit %d times, want 1", got)
	}
	if len(first) != 1 || len(second) != 1 || first[0].ID != second[0].ID {
		t.Errorf("cached result mismatch: first=%v second=%v", first, second)
	}
}

func TestNoCachingWhenDisabled(t *testing.T) {
	c, log := newTestClient(t, autoCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		default:
			fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
		}
	})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10); err != nil {
			t.Fatal(err)
		}
	}
	if got := log.count("/r/golang/hot.json"); got != 2 {
		t.Errorf("data endpoint hit %d times with cache disabled, want 2", got)
	}
}

// A cache hit returns before any auth work: even with an expired token and a
// broken token endpoint, the cached response is served.
func TestCacheLookupHappensBeforeAuth(t *testing.T) {
	var tokenBroken bool
	var mu sync.Mutex
	cfg := autoCfg()
	cfg.Cache = config.CacheConfig{Enabled: true, MaxBytes: 1 << 20}
	c, _ := newTestClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			mu.Lock()
			broken := tokenBroken
			mu.Unlock()
			if broken {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			writeTokenJSON(w, "tok", 3600)
		default:
			fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
		}
	})
	ctx := context.Background()
	if _, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10); err != nil {
		t.Fatal(err)
	}

	// Invalidate auth state and break the token endpoint.
	mu.Lock()
	tokenBroken = true
	mu.Unlock()
	c.mu.Lock()
	c.authenticated = false
	c.accessToken = ""
	c.mu.Unlock()

	// Identical URL: cache hit, no auth attempted.
	if _, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10); err != nil {
		t.Fatalf("cache hit should bypass auth entirely, got error: %v", err)
	}
	// Different URL: cache miss → auth runs → fails, proving auth was needed.
	if _, err := c.BrowseSubreddit(ctx, "golang", "new", "week", 10); err == nil {
		t.Fatal("expected auth failure on cache miss, got nil")
	}
}

// Single 401 retry: re-authenticate once, retry once, and the retry response
// is NOT cached.
func TestUnauthorizedRetryOnceAndRetryNotCached(t *testing.T) {
	var dataCalls int
	var mu sync.Mutex
	cfg := autoCfg()
	cfg.Cache = config.CacheConfig{Enabled: true, MaxBytes: 1 << 20}
	c, log := newTestClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/r/golang/hot.json":
			mu.Lock()
			dataCalls++
			n := dataCalls
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	// Call 1: 401 then retried once → success, but the retry is not stored.
	posts, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10)
	if err != nil {
		t.Fatalf("401-retry path failed: %v", err)
	}
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want 1", len(posts))
	}
	if got := log.count("/r/golang/hot.json"); got != 2 {
		t.Errorf("data endpoint hit %d times after 401+retry, want 2", got)
	}

	// Call 2: same URL — must go to the network again (retry was NOT cached),
	// and this straight-through success IS cached.
	if _, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10); err != nil {
		t.Fatal(err)
	}
	if got := log.count("/r/golang/hot.json"); got != 3 {
		t.Errorf("data endpoint hit %d times, want 3 (retry response must not be cached)", got)
	}

	// Call 3: now served from cache.
	if _, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10); err != nil {
		t.Fatal(err)
	}
	if got := log.count("/r/golang/hot.json"); got != 3 {
		t.Errorf("data endpoint hit %d times, want 3 (straight-through success should be cached)", got)
	}
}

// When the 401 lands inside the token-expiry margin, the retry carries a
// freshly fetched token.
func TestUnauthorizedRetryReauthenticates(t *testing.T) {
	var tokenCalls, dataCalls int
	var mu sync.Mutex
	c, log := newTestClient(t, autoCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			mu.Lock()
			tokenCalls++
			n := tokenCalls
			mu.Unlock()
			// expires_in 5s < 30s margin: every authenticate() refetches.
			writeTokenJSON(w, fmt.Sprintf("tok-%d", n), 5)
		case "/r/golang/hot.json":
			mu.Lock()
			dataCalls++
			n := dataCalls
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
		default:
			http.NotFound(w, r)
		}
	})
	if _, err := c.BrowseSubreddit(context.Background(), "golang", "hot", "week", 10); err != nil {
		t.Fatal(err)
	}
	if got := log.count(tokenPath); got != 2 {
		t.Errorf("token endpoint hit %d times, want 2 (initial + 401 re-auth)", got)
	}
	last, _ := log.last("/r/golang/hot.json")
	if got := last.Header.Get("Authorization"); got != "Bearer tok-2" {
		t.Errorf("retry Authorization = %q, want Bearer tok-2", got)
	}
}

// In anonymous mode authenticated is never true, so a 401 is returned as-is
// with no retry.
func TestAnonymous401NoRetry(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	_, err := c.GetUser(context.Background(), "bob")
	if err == nil || err.Error() != "Failed to get user info for bob: HTTP 401" {
		t.Errorf("error = %v, want 'Failed to get user info for bob: HTTP 401'", err)
	}
	if got := log.count("/user/bob/about.json"); got != 1 {
		t.Errorf("data endpoint hit %d times, want 1 (no retry without prior auth)", got)
	}
}

// ---------------------------------------------------------------------------
// Read methods: endpoints, params, parsing
// ---------------------------------------------------------------------------

func TestGetUserParsing(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantTotal int
	}{
		{
			"total_karma present",
			`{"kind":"t2","data":{"name":"bob","id":"x1","comment_karma":10,"link_karma":20,"total_karma":500,"is_mod":true,"is_gold":true,"is_employee":false,"created_utc":1600000000}}`,
			500,
		},
		{
			"total_karma absent falls back to sum",
			`{"kind":"t2","data":{"name":"bob","id":"x1","comment_karma":10,"link_karma":20,"created_utc":1600000000}}`,
			30,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/user/bob/about.json" {
					t.Errorf("path = %s", r.URL.Path)
				}
				fmt.Fprint(w, tt.body)
			})
			user, err := c.GetUser(context.Background(), "bob")
			if err != nil {
				t.Fatal(err)
			}
			if user.TotalKarma != tt.wantTotal {
				t.Errorf("TotalKarma = %d, want %d", user.TotalKarma, tt.wantTotal)
			}
			if user.ProfileURL != "https://reddit.com/user/bob" {
				t.Errorf("ProfileURL = %q", user.ProfileURL)
			}
		})
	}
}

func TestGetUserHTTPError(t *testing.T) {
	c, _ := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	_, err := c.GetUser(context.Background(), "ghost")
	if err == nil || err.Error() != "Failed to get user info for ghost: HTTP 404" {
		t.Errorf("error = %v, want verbatim HTTP message", err)
	}
}

func TestGetSubredditInfoParsing(t *testing.T) {
	c, _ := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/r/golang/about.json" {
			t.Errorf("path = %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"kind":"t5","data":{"display_name":"golang","title":"Go","description":"d","public_description":"pd","subscribers":250000,"active_user_count":null,"created_utc":1201233135,"over18":false,"subreddit_type":"public","url":"/r/golang/"}}`)
	})
	sub, err := c.GetSubredditInfo(context.Background(), "golang")
	if err != nil {
		t.Fatal(err)
	}
	if sub.DisplayName != "golang" || sub.Subscribers != 250000 {
		t.Errorf("parsed = %+v", sub)
	}
	if sub.ActiveUserCount != nil {
		t.Errorf("ActiveUserCount = %v, want nil for wire null", *sub.ActiveUserCount)
	}
}

func TestGetTopPostsParams(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
	})
	ctx := context.Background()
	if _, err := c.GetTopPosts(ctx, "golang", "month", 17); err != nil {
		t.Fatal(err)
	}
	rec, ok := log.last("/r/golang/top.json")
	if !ok {
		t.Fatal("expected /r/golang/top.json request")
	}
	if rec.Query.Get("t") != "month" || rec.Query.Get("limit") != "17" {
		t.Errorf("query = %v", rec.Query)
	}

	// Home feed: subreddit == "" → /top.json.
	if _, err := c.GetTopPosts(ctx, "", "week", 10); err != nil {
		t.Fatal(err)
	}
	if _, ok := log.last("/top.json"); !ok {
		t.Error("expected home-feed /top.json request")
	}
}

func TestBrowseSubreddit(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
	})
	ctx := context.Background()

	// Invalid sort: verbatim error, no HTTP call.
	_, err := c.BrowseSubreddit(ctx, "golang", "weird", "week", 10)
	want := `Invalid sort "weird". Valid options are: hot, new, top, rising, controversial`
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
	log.mu.Lock()
	if len(log.reqs) != 0 {
		t.Errorf("invalid sort must not hit the network, saw %d requests", len(log.reqs))
	}
	log.mu.Unlock()

	// hot: no t param.
	if _, err := c.BrowseSubreddit(ctx, "golang", "hot", "week", 10); err != nil {
		t.Fatal(err)
	}
	rec, _ := log.last("/r/golang/hot.json")
	if rec.Query.Has("t") {
		t.Errorf("hot must not send t param, query = %v", rec.Query)
	}
	if rec.Query.Get("limit") != "10" {
		t.Errorf("limit = %q", rec.Query.Get("limit"))
	}

	// controversial: t param present.
	if _, err := c.BrowseSubreddit(ctx, "golang", "controversial", "year", 10); err != nil {
		t.Fatal(err)
	}
	rec, _ = log.last("/r/golang/controversial.json")
	if rec.Query.Get("t") != "year" {
		t.Errorf("controversial t = %q, want year", rec.Query.Get("t"))
	}

	// home feed.
	if _, err := c.BrowseSubreddit(ctx, "", "rising", "week", 10); err != nil {
		t.Fatal(err)
	}
	if _, ok := log.last("/rising.json"); !ok {
		t.Error("expected home-feed /rising.json request")
	}
}

func TestGetPost(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/r/golang/comments/abc.json":
			fmt.Fprint(w, "["+listingJSON(childJSON("t3", postData("abc", "Hello")))+","+listingJSON()+"]")
		case "/api/info.json":
			if r.URL.Query().Get("id") == "t3_abc" {
				fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
			} else {
				fmt.Fprint(w, listingJSON())
			}
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	// With subreddit: comments endpoint, first listing's first child.
	post, err := c.GetPost(ctx, "abc", "golang")
	if err != nil {
		t.Fatal(err)
	}
	if post.ID != "abc" || post.Title != "Hello" || post.Edited {
		t.Errorf("post = %+v", post)
	}

	// FIX (decisions §3): t3_-prefixed id is stripped, not doubled.
	if _, err := c.GetPost(ctx, "t3_abc", "golang"); err != nil {
		t.Fatalf("t3_-prefixed id must be stripped: %v", err)
	}
	if got := log.count("/r/golang/comments/abc.json"); got != 2 {
		t.Errorf("comments endpoint hit %d times, want 2 (prefixed id reuses stripped path)", got)
	}

	// Without subreddit: /api/info.json, id=t3_<bare>, including strip fix.
	if _, err := c.GetPost(ctx, "t3_abc", ""); err != nil {
		t.Fatalf("info path with prefixed id: %v", err)
	}
	rec, _ := log.last("/api/info.json")
	if got := rec.Query.Get("id"); got != "t3_abc" {
		t.Errorf("info id = %q, want t3_abc (no double prefix)", got)
	}

	// Not found.
	_, err = c.GetPost(ctx, "missing", "")
	if err == nil || err.Error() != "Post with ID missing not found" {
		t.Errorf("error = %v, want 'Post with ID missing not found'", err)
	}
}

func TestGetTrendingSubreddits(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, listingJSON(
			childJSON("t5", `{"display_name":"funny"}`),
			childJSON("t5", `{"display_name":"AskReddit"}`),
		))
	})
	names, err := c.GetTrendingSubreddits(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "funny" || names[1] != "AskReddit" {
		t.Errorf("names = %v", names)
	}
	rec, _ := log.last("/subreddits/popular.json")
	if rec.Query.Get("limit") != "5" {
		t.Errorf("limit = %q", rec.Query.Get("limit"))
	}
}

func TestGetUserPostsFiltersKind(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, listingJSON(
			childJSON("t3", postData("p1", "P1")),
			childJSON("t1", commentData("c1", "hi", "")),
			childJSON("t3", postData("p2", "P2")),
		))
	})
	posts, err := c.GetUserPosts(context.Background(), "bob", UserPostsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 2 || posts[0].ID != "p1" || posts[1].ID != "p2" {
		t.Errorf("posts = %+v", posts)
	}
	rec, _ := log.last("/user/bob/submitted.json")
	if rec.Query.Get("sort") != "new" || rec.Query.Get("t") != "all" || rec.Query.Get("limit") != "25" {
		t.Errorf("default params not applied: %v", rec.Query)
	}
}

func TestGetUserCommentsParsing(t *testing.T) {
	c, _ := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/bob/comments.json" {
			t.Errorf("path = %s", r.URL.Path)
		}
		fmt.Fprint(w, listingJSON(
			childJSON("t1", `{"id":"c1","author":"bob","score":5,"controversiality":0,"subreddit":"golang","link_title":"Some Post","created_utc":1700000002,"edited":false,"is_submitter":false,"permalink":"/r/golang/comments/abc/x/c1/"}`),
			childJSON("t3", postData("p1", "P1")),
		))
	})
	comments, err := c.GetUserComments(context.Background(), "bob", UserCommentsOptions{Sort: "top", TimeFilter: "year", Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 {
		t.Fatalf("got %d comments, want 1 (t3 filtered out)", len(comments))
	}
	got := comments[0]
	if got.Body != "" {
		t.Errorf("absent body must map to \"\", got %q", got.Body)
	}
	if got.SubmissionTitle != "Some Post" {
		t.Errorf("SubmissionTitle = %q", got.SubmissionTitle)
	}
	if got.Depth != 0 || got.ParentID != "" {
		t.Errorf("Depth/ParentID must stay zero: %+v", got)
	}
}

// ---------------------------------------------------------------------------
// SearchReddit: params + decisions §4 t5/t2 parsing
// ---------------------------------------------------------------------------

func TestSearchRedditParams(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, listingJSON())
	})
	ctx := context.Background()

	// Site-wide: no restrict_sr; client defaults applied.
	if _, err := c.SearchReddit(ctx, "go generics", SearchOptions{}); err != nil {
		t.Fatal(err)
	}
	rec, _ := log.last("/search.json")
	if rec.Query.Get("q") != "go generics" {
		t.Errorf("q = %q", rec.Query.Get("q"))
	}
	if rec.Query.Get("sort") != "relevance" || rec.Query.Get("t") != "all" ||
		rec.Query.Get("limit") != "25" || rec.Query.Get("type") != "link" {
		t.Errorf("defaults not applied: %v", rec.Query)
	}
	if rec.Query.Has("restrict_sr") {
		t.Errorf("restrict_sr must be absent without subreddit: %v", rec.Query)
	}

	// Subreddit-scoped: restrict_sr=true.
	if _, err := c.SearchReddit(ctx, "x", SearchOptions{Subreddit: "golang", Sort: "top", TimeFilter: "week", Limit: 7, Type: "sr"}); err != nil {
		t.Fatal(err)
	}
	rec, _ = log.last("/r/golang/search.json")
	if rec.Query.Get("restrict_sr") != "true" {
		t.Errorf("restrict_sr = %q, want true", rec.Query.Get("restrict_sr"))
	}
	if rec.Query.Get("sort") != "top" || rec.Query.Get("t") != "week" ||
		rec.Query.Get("limit") != "7" || rec.Query.Get("type") != "sr" {
		t.Errorf("explicit params not sent: %v", rec.Query)
	}
}

func TestSearchRedditParsesT5AndT2(t *testing.T) {
	c, _ := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, listingJSON(
			childJSON("t3", postData("p1", "A post")),
			childJSON("t5", `{"id":"2rc7j","display_name":"golang","title":"The Go Programming Language","public_description":"Gophers unite","subscribers":250000,"created_utc":1201233135,"over18":false,"url":"/r/golang/"}`),
			childJSON("t2", `{"id":"u9x","name":"gopher","link_karma":100,"comment_karma":200,"created_utc":1300000000}`),
			childJSON("t2", `{"id":"u9y","name":"ferret","link_karma":1,"comment_karma":2,"total_karma":9000,"created_utc":1300000001}`),
			childJSON("more", `{"count":3,"children":["x"]}`),
		))
	})
	posts, err := c.SearchReddit(context.Background(), "go", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 4 {
		t.Fatalf("got %d results, want 4 (t3+t5+t2+t2; 'more' skipped)", len(posts))
	}

	// Every result carries its actual kind so the tool layer can render
	// per-child templates even in mixed-kind listings (decisions §4).
	for i, wantKind := range []string{"t3", "t5", "t2", "t2"} {
		if posts[i].Kind != wantKind {
			t.Errorf("posts[%d].Kind = %q, want %q", i, posts[i].Kind, wantKind)
		}
	}

	if posts[0].ID != "p1" || posts[0].Title != "A post" {
		t.Errorf("t3 result = %+v", posts[0])
	}

	sr := posts[1]
	if sr.ID != "2rc7j" || sr.Title != "The Go Programming Language" || sr.Subreddit != "golang" {
		t.Errorf("t5 result = %+v", sr)
	}
	if sr.Score != 250000 {
		t.Errorf("t5 Score (subscribers) = %d, want 250000", sr.Score)
	}
	if sr.Selftext != "Gophers unite" || sr.Permalink != "/r/golang/" || sr.URL != "https://reddit.com/r/golang/" {
		t.Errorf("t5 mapping = %+v", sr)
	}

	u := posts[2]
	if u.ID != "u9x" || u.Title != "gopher" || u.Author != "gopher" {
		t.Errorf("t2 result = %+v", u)
	}
	if u.Score != 300 {
		t.Errorf("t2 Score (karma fallback link+comment) = %d, want 300", u.Score)
	}
	if u.Permalink != "/user/gopher" || u.URL != "https://reddit.com/user/gopher" {
		t.Errorf("t2 mapping = %+v", u)
	}
	if posts[3].Score != 9000 {
		t.Errorf("t2 Score (total_karma present) = %d, want 9000", posts[3].Score)
	}
}

func TestSearchRedditHTTPError(t *testing.T) {
	c, _ := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	_, err := c.SearchReddit(context.Background(), "go", SearchOptions{})
	if err == nil || err.Error() != "Failed to search Reddit: HTTP 500" {
		t.Errorf("error = %v, want 'Failed to search Reddit: HTTP 500'", err)
	}
}

// ---------------------------------------------------------------------------
// GetPostComments: pre-order DFS flattening
// ---------------------------------------------------------------------------

func TestGetPostCommentsFlattening(t *testing.T) {
	// Tree:
	//   c1 (depth 0)
	//     c2 (depth 1)
	//       c3 (depth 2)
	//     [more stub — skipped, subtree dropped]
	//   [t1 with absent body — skipped]
	//   c4 (depth 0)
	c3 := childJSON("t1", commentData("c3", "deep", ""))
	c2 := childJSON("t1", commentData("c2", "mid", listingJSON(c3)))
	moreStub := childJSON("more", `{"count":12,"children":["zzz"]}`)
	c1 := childJSON("t1", commentData("c1", "top", listingJSON(c2, moreStub)))
	noBody := childJSON("t1", `{"id":"nb","author":"x","score":1,"replies":""}`)
	c4 := childJSON("t1", commentData("c4", "second top", ""))

	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/r/golang/comments/abc.json" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "["+
			listingJSON(childJSON("t3", postData("abc", "Parent Title")))+","+
			listingJSON(c1, moreStub, noBody, c4)+
			"]")
	})

	// FIX (decisions §3): prefixed post id is stripped.
	result, err := c.GetPostComments(context.Background(), "t3_abc", "golang", PostCommentsOptions{Sort: "top", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := log.last("/r/golang/comments/abc.json")
	if rec.Query.Get("sort") != "top" || rec.Query.Get("limit") != "50" {
		t.Errorf("query = %v", rec.Query)
	}

	if result.Post.ID != "abc" || result.Post.Title != "Parent Title" {
		t.Errorf("post = %+v", result.Post)
	}

	wantOrder := []struct {
		id    string
		depth int
	}{
		{"c1", 0}, {"c2", 1}, {"c3", 2}, {"c4", 0},
	}
	if len(result.Comments) != len(wantOrder) {
		t.Fatalf("got %d comments, want %d: %+v", len(result.Comments), len(wantOrder), result.Comments)
	}
	for i, want := range wantOrder {
		got := result.Comments[i]
		if got.ID != want.id || got.Depth != want.depth {
			t.Errorf("comments[%d] = {ID:%s Depth:%d}, want {ID:%s Depth:%d}", i, got.ID, got.Depth, want.id, want.depth)
		}
		if got.SubmissionTitle != "Parent Title" {
			t.Errorf("comments[%d].SubmissionTitle = %q, want parent post title", i, got.SubmissionTitle)
		}
	}
	// Spot-check the rest of the mapping, incl. numeric `edited` → true.
	c1got := result.Comments[0]
	if c1got.Body != "top" || !c1got.Edited || !c1got.IsSubmitter || c1got.Controversiality != 1 || c1got.ParentID != "t3_abc" {
		t.Errorf("c1 mapping = %+v", c1got)
	}
}

func TestGetPostCommentsHTTPError(t *testing.T) {
	c, _ := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	_, err := c.GetPostComments(context.Background(), "abc", "golang", PostCommentsOptions{})
	if err == nil || err.Error() != "Failed to get comments: HTTP 404" {
		t.Errorf("error = %v, want 'Failed to get comments: HTTP 404'", err)
	}
}

// ---------------------------------------------------------------------------
// Write methods
// ---------------------------------------------------------------------------

func TestValidateWriteAccess(t *testing.T) {
	noUserCreds := autoCfg()

	anonNoCreds := anonCfg()

	noAppCreds := &config.Config{ // decisions §7 fix
		UserAgent: "ua",
		AuthMode:  config.AuthModeAuto,
		Username:  "alice",
		Password:  "pw",
	}

	full := writeCfg()

	tests := []struct {
		name    string
		cfg     *config.Config
		wantErr string
	}{
		{"missing user creds (auto)", noUserCreds, "Write operations require REDDIT_USERNAME and REDDIT_PASSWORD"},
		{"missing user creds (anonymous)", anonNoCreds, "Write operations not available in anonymous mode. Set REDDIT_USERNAME, REDDIT_PASSWORD and use 'auto' or 'authenticated' mode."},
		{"missing app creds (decisions §7)", noAppCreds, "Write operations require REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET (Reddit app credentials) in addition to REDDIT_USERNAME and REDDIT_PASSWORD"},
		{"all credentials", full, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := New(tt.cfg)
			err := c.validateWriteAccess()
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestWriteOpsRejectedWithoutCredentialsBeforeHTTP(t *testing.T) {
	c, log := newTestClient(t, autoCfg(), func(w http.ResponseWriter, r *http.Request) {})
	ctx := context.Background()
	wantErr := "Write operations require REDDIT_USERNAME and REDDIT_PASSWORD"

	if _, err := c.CreatePost(ctx, "golang", "t", "c", true); err == nil || err.Error() != wantErr {
		t.Errorf("CreatePost error = %v", err)
	}
	if _, err := c.ReplyToPost(ctx, "abc", "c"); err == nil || err.Error() != wantErr {
		t.Errorf("ReplyToPost error = %v", err)
	}
	if err := c.EditPost(ctx, "abc", "c"); err == nil || err.Error() != wantErr {
		t.Errorf("EditPost error = %v", err)
	}
	if err := c.DeletePost(ctx, "abc"); err == nil || err.Error() != wantErr {
		t.Errorf("DeletePost error = %v", err)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.reqs) != 0 {
		t.Errorf("credential-less writes must not hit the network, saw %d requests", len(log.reqs))
	}
}

func TestCreatePostSelf(t *testing.T) {
	c, log := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/submit":
			fmt.Fprint(w, `{"json":{"errors":[],"data":{"id":"newpost","name":"t3_newpost","url":"https://reddit.com/r/golang/comments/newpost/x/"}}}`)
		case "/r/golang/comments/newpost.json":
			fmt.Fprint(w, "["+listingJSON(childJSON("t3", postData("newpost", "My Title")))+","+listingJSON()+"]")
		default:
			http.NotFound(w, r)
		}
	})
	c.appendDisclosure = func(s string) string { return s + "<FOOTER>" }

	post, err := c.CreatePost(context.Background(), "golang", "My Title", "Content", true)
	if err != nil {
		t.Fatal(err)
	}

	sub, _ := log.last("/api/submit")
	if sub.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", sub.Method)
	}
	if got := sub.Form.Get("sr"); got != "golang" {
		t.Errorf("sr = %q", got)
	}
	if got := sub.Form.Get("kind"); got != "self" {
		t.Errorf("kind = %q, want self", got)
	}
	if got := sub.Form.Get("title"); got != "My Title" {
		t.Errorf("title = %q", got)
	}
	if got := sub.Form.Get("text"); got != "Content<FOOTER>" {
		t.Errorf("text = %q, want footer appended to self posts", got)
	}
	if sub.Form.Has("url") {
		t.Error("self post must not send url field")
	}
	if got := sub.Form.Get("api_type"); got != "json" {
		t.Errorf("api_type = %q", got)
	}

	// The created post is re-fetched and the parsed result returned.
	if got := log.count("/r/golang/comments/newpost.json"); got != 1 {
		t.Errorf("refetch endpoint hit %d times, want 1", got)
	}
	if post.ID != "newpost" || post.Title != "My Title" {
		t.Errorf("post = %+v", post)
	}
}

func TestCreatePostLinkSkipsFooter(t *testing.T) {
	c, log := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/submit":
			fmt.Fprint(w, `{"json":{"errors":[],"data":{"id":"lnk1"}}}`)
		case "/r/golang/comments/lnk1.json":
			fmt.Fprint(w, "["+listingJSON(childJSON("t3", postData("lnk1", "Link")))+","+listingJSON()+"]")
		default:
			http.NotFound(w, r)
		}
	})
	c.appendDisclosure = func(s string) string { return s + "<FOOTER>" }

	if _, err := c.CreatePost(context.Background(), "golang", "Link", "https://example.com", false); err != nil {
		t.Fatal(err)
	}
	sub, _ := log.last("/api/submit")
	if got := sub.Form.Get("kind"); got != "link" {
		t.Errorf("kind = %q, want link", got)
	}
	if got := sub.Form.Get("url"); got != "https://example.com" {
		t.Errorf("url = %q, footer must never touch link URLs", got)
	}
	if sub.Form.Has("text") {
		t.Error("link post must not send text field")
	}
}

func TestCreatePostErrorsEnvelope(t *testing.T) {
	c, _ := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/submit":
			fmt.Fprint(w, `{"json":{"errors":[["SUBREDDIT_NOEXIST","that subreddit doesn't exist","sr"],["RATELIMIT","you are doing that too much","ratelimit"]],"data":{}}}`)
		default:
			http.NotFound(w, r)
		}
	})
	_, err := c.CreatePost(context.Background(), "nope", "T", "C", true)
	want := "Reddit API errors: that subreddit doesn't exist, you are doing that too much"
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestCreatePostIDFallbackToName(t *testing.T) {
	c, log := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/submit":
			fmt.Fprint(w, `{"json":{"errors":[],"data":{"name":"t3_fromname"}}}`)
		case "/r/golang/comments/fromname.json":
			fmt.Fprint(w, "["+listingJSON(childJSON("t3", postData("fromname", "T")))+","+listingJSON()+"]")
		default:
			http.NotFound(w, r)
		}
	})
	post, err := c.CreatePost(context.Background(), "golang", "T", "C", true)
	if err != nil {
		t.Fatal(err)
	}
	if post.ID != "fromname" {
		t.Errorf("post.ID = %q, want fromname (t3_ stripped from data.name)", post.ID)
	}
	if got := log.count("/r/golang/comments/fromname.json"); got != 1 {
		t.Errorf("refetch hit %d times, want 1", got)
	}
}

func TestCreatePostNoIDError(t *testing.T) {
	c, _ := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/submit":
			fmt.Fprint(w, `{"json":{"errors":[],"data":{}}}`)
		default:
			http.NotFound(w, r)
		}
	})
	_, err := c.CreatePost(context.Background(), "golang", "T", "C", true)
	if err == nil || err.Error() != "No post ID returned from Reddit" {
		t.Errorf("error = %v, want 'No post ID returned from Reddit'", err)
	}
}

func TestCreatePostHTTPError(t *testing.T) {
	c, _ := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	_, err := c.CreatePost(context.Background(), "golang", "T", "C", true)
	if err == nil || err.Error() != "Failed to create post: HTTP 500" {
		t.Errorf("error = %v, want 'Failed to create post: HTTP 500'", err)
	}
}

func TestReplyToPost(t *testing.T) {
	c, log := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/info.json":
			fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
		case "/api/comment":
			fmt.Fprint(w, `{"json":{"errors":[],"data":{"things":[{"kind":"t1","data":{"id":"newc1","subreddit":"golang","link_title":"Hello","permalink":"/r/golang/comments/abc/x/newc1/"}}]}}}`)
		default:
			http.NotFound(w, r)
		}
	})
	c.appendDisclosure = func(s string) string { return s + "<FOOTER>" }
	fixed := time.Unix(1750000000, 500_000_000)
	c.now = func() time.Time { return fixed }

	comment, err := c.ReplyToPost(context.Background(), "abc", "Great post!")
	if err != nil {
		t.Fatal(err)
	}

	// Preflight existence check ran for the non-t1 target, with bare id.
	info, ok := log.last("/api/info.json")
	if !ok {
		t.Fatal("expected /api/info.json existence preflight")
	}
	if got := info.Query.Get("id"); got != "t3_abc" {
		t.Errorf("preflight id = %q, want t3_abc", got)
	}

	// Comment form.
	cm, _ := log.last("/api/comment")
	if got := cm.Form.Get("thing_id"); got != "t3_abc" {
		t.Errorf("thing_id = %q, want t3_abc", got)
	}
	if got := cm.Form.Get("text"); got != "Great post!<FOOTER>" {
		t.Errorf("text = %q, want footer appended", got)
	}
	if got := cm.Form.Get("api_type"); got != "json" {
		t.Errorf("api_type = %q", got)
	}

	// Synthetic response.
	if comment.ID != "newc1" || comment.Author != "alice" {
		t.Errorf("comment = %+v", comment)
	}
	if comment.Body != "Great post!" {
		t.Errorf("Body = %q, want ORIGINAL pre-footer content", comment.Body)
	}
	if comment.Score != 1 || comment.Controversiality != 0 || comment.Edited || comment.IsSubmitter {
		t.Errorf("synthetic fields wrong: %+v", comment)
	}
	if comment.Subreddit != "golang" || comment.SubmissionTitle != "Hello" || comment.Permalink != "/r/golang/comments/abc/x/newc1/" {
		t.Errorf("response fields wrong: %+v", comment)
	}
	wantCreated := float64(fixed.UnixMilli()) / 1000
	if comment.CreatedUTC != wantCreated {
		t.Errorf("CreatedUTC = %v, want %v (client clock)", comment.CreatedUTC, wantCreated)
	}
}

func TestReplyToPostT1TargetSkipsPreflight(t *testing.T) {
	c, log := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/comment":
			fmt.Fprint(w, `{"json":{"errors":[],"data":{"things":[{"kind":"t1","data":{"id":"newc2","subreddit":"golang","permalink":"/p/"}}]}}}`)
		default:
			http.NotFound(w, r)
		}
	})
	comment, err := c.ReplyToPost(context.Background(), "t1_parent", "Nested reply")
	if err != nil {
		t.Fatal(err)
	}
	if got := log.count("/api/info.json"); got != 0 {
		t.Errorf("t1_ target must skip the existence preflight, saw %d calls", got)
	}
	cm, _ := log.last("/api/comment")
	if got := cm.Form.Get("thing_id"); got != "t1_parent" {
		t.Errorf("thing_id = %q, want t1_parent preserved", got)
	}
	if comment.SubmissionTitle != "" {
		t.Errorf("SubmissionTitle = %q, want \"\" for absent link_title", comment.SubmissionTitle)
	}
}

func TestReplyToPostNonexistentTarget(t *testing.T) {
	c, _ := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/info.json":
			fmt.Fprint(w, listingJSON()) // empty children
		default:
			http.NotFound(w, r)
		}
	})
	_, err := c.ReplyToPost(context.Background(), "ghost", "hi")
	if err == nil || err.Error() != "Post with ID ghost does not exist or is not accessible" {
		t.Errorf("error = %v, want verbatim does-not-exist message", err)
	}
}

func TestReplyToPostErrorBranches(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		wantErr string
	}{
		{
			"errors envelope",
			`{"json":{"errors":[["THREAD_LOCKED","that thread is locked","parent"]],"data":{}}}`,
			"Reddit API errors: that thread is locked",
		},
		{
			"unparseable response",
			`{"json":{"errors":[],"data":{}}}`,
			"Failed to parse reply response",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case tokenPath:
					writeTokenJSON(w, "tok", 3600)
				case "/api/info.json":
					fmt.Fprint(w, listingJSON(childJSON("t3", postData("abc", "Hello"))))
				case "/api/comment":
					fmt.Fprint(w, tt.payload)
				default:
					http.NotFound(w, r)
				}
			})
			_, err := c.ReplyToPost(context.Background(), "abc", "hi")
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestDeletePostAndComment(t *testing.T) {
	c, log := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/del":
			fmt.Fprint(w, "{}")
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	if err := c.DeletePost(ctx, "abc"); err != nil {
		t.Fatal(err)
	}
	rec, _ := log.last("/api/del")
	if got := rec.Form.Get("id"); got != "t3_abc" {
		t.Errorf("delete id = %q, want t3_abc", got)
	}
	if rec.Form.Has("api_type") {
		t.Error("/api/del must not send api_type")
	}

	if err := c.DeletePost(ctx, "t1_xyz"); err != nil {
		t.Fatal(err)
	}
	rec, _ = log.last("/api/del")
	if got := rec.Form.Get("id"); got != "t1_xyz" {
		t.Errorf("delete id = %q, want t1_xyz preserved (post ops can target comments)", got)
	}

	if err := c.DeleteComment(ctx, "xyz"); err != nil {
		t.Fatal(err)
	}
	rec, _ = log.last("/api/del")
	if got := rec.Form.Get("id"); got != "t1_xyz" {
		t.Errorf("comment delete id = %q, want t1_xyz", got)
	}

	// FIX (decisions §3): t3_ input to a comment op errors before HTTP.
	before := log.count("/api/del")
	err := c.DeleteComment(ctx, "t3_abc")
	if err == nil || !strings.Contains(err.Error(), `"t3_" is a post ID prefix`) {
		t.Errorf("DeleteComment(t3_abc) error = %v, want clear post-prefix rejection", err)
	}
	if got := log.count("/api/del"); got != before {
		t.Error("rejected comment delete must not hit the network")
	}
}

func TestDeletePostHTTPError(t *testing.T) {
	c, _ := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		default:
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, "forbidden")
		}
	})
	err := c.DeletePost(context.Background(), "abc")
	if err == nil || err.Error() != "HTTP 403: forbidden" {
		t.Errorf("error = %v, want 'HTTP 403: forbidden'", err)
	}
}

func TestEditPostAndComment(t *testing.T) {
	c, log := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			writeTokenJSON(w, "tok", 3600)
		case "/api/editusertext":
			fmt.Fprint(w, `{"json":{"errors":[],"data":{"things":[]}}}`)
		default:
			http.NotFound(w, r)
		}
	})
	c.appendDisclosure = func(s string) string { return s + "<FOOTER>" }
	ctx := context.Background()

	if err := c.EditPost(ctx, "abc", "new text"); err != nil {
		t.Fatal(err)
	}
	rec, _ := log.last("/api/editusertext")
	if got := rec.Form.Get("thing_id"); got != "t3_abc" {
		t.Errorf("thing_id = %q, want t3_abc", got)
	}
	if got := rec.Form.Get("text"); got != "new text<FOOTER>" {
		t.Errorf("text = %q, want footer appended on edits", got)
	}
	if got := rec.Form.Get("api_type"); got != "json" {
		t.Errorf("api_type = %q", got)
	}

	if err := c.EditComment(ctx, "xyz", "fixed"); err != nil {
		t.Fatal(err)
	}
	rec, _ = log.last("/api/editusertext")
	if got := rec.Form.Get("thing_id"); got != "t1_xyz" {
		t.Errorf("comment edit thing_id = %q, want t1_xyz", got)
	}

	// FIX (decisions §3): t3_ input to a comment op errors before HTTP.
	before := log.count("/api/editusertext")
	err := c.EditComment(ctx, "t3_abc", "x")
	if err == nil || !strings.Contains(err.Error(), `"t3_" is a post ID prefix`) {
		t.Errorf("EditComment(t3_abc) error = %v, want clear post-prefix rejection", err)
	}
	if got := log.count("/api/editusertext"); got != before {
		t.Error("rejected comment edit must not hit the network")
	}
}

func TestEditPostErrors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		payload string
		wantErr string
	}{
		{"http error", http.StatusInternalServerError, "", "Failed to edit: HTTP 500"},
		{"errors envelope", http.StatusOK, `{"json":{"errors":[["NOT_AUTHOR","you can't edit that","thing_id"]]}}`, "Reddit API errors: you can't edit that"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, writeCfg(), func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case tokenPath:
					writeTokenJSON(w, "tok", 3600)
				default:
					w.WriteHeader(tt.status)
					fmt.Fprint(w, tt.payload)
				}
			})
			err := c.EditPost(context.Background(), "abc", "x")
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// CheckPostExists never errors and strips a t3_ prefix.
func TestCheckPostExists(t *testing.T) {
	c, log := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("id") == "t3_real" {
			fmt.Fprint(w, listingJSON(childJSON("t3", postData("real", "R"))))
			return
		}
		fmt.Fprint(w, listingJSON())
	})
	ctx := context.Background()
	if !c.CheckPostExists(ctx, "real") {
		t.Error("existing post reported missing")
	}
	if !c.CheckPostExists(ctx, "t3_real") {
		t.Error("t3_-prefixed id must be stripped, not doubled")
	}
	rec, _ := log.last("/api/info.json")
	if got := rec.Query.Get("id"); got != "t3_real" {
		t.Errorf("id = %q, want t3_real", got)
	}
	if c.CheckPostExists(ctx, "ghost") {
		t.Error("missing post reported existing")
	}
}

func TestCheckPostExistsNeverErrors(t *testing.T) {
	c, _ := newTestClient(t, anonCfg(), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	if c.CheckPostExists(context.Background(), "abc") {
		t.Error("HTTP failure must yield false")
	}
}

// ---------------------------------------------------------------------------
// decisions §5: record-on-success wiring (RecordWrite committed only AFTER a
// successful API call; failed writes never reach the guard's commit hook)
// ---------------------------------------------------------------------------

func TestRecordWriteOnSuccessWiring(t *testing.T) {
	newSpyClient := func(t *testing.T, handler http.HandlerFunc) (*Client, *spyGuard) {
		t.Helper()
		c, _ := newTestClient(t, writeCfg(), handler)
		spy := &spyGuard{}
		c.guard = spy
		c.appendDisclosure = func(s string) string { return s + "<FOOTER>" }
		return c, spy
	}
	okToken := func(w http.ResponseWriter) { writeTokenJSON(w, "tok", 3600) }

	t.Run("CreatePost success records title+content with subreddit", func(t *testing.T) {
		c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case tokenPath:
				okToken(w)
			case "/api/submit":
				fmt.Fprint(w, `{"json":{"errors":[],"data":{"id":"np1"}}}`)
			case "/r/golang/comments/np1.json":
				fmt.Fprint(w, "["+listingJSON(childJSON("t3", postData("np1", "My Title")))+","+listingJSON()+"]")
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.CreatePost(context.Background(), "golang", "My Title", "Content", true); err != nil {
			t.Fatal(err)
		}
		want := []recordedWrite{{"My TitleContent", "golang"}}
		if got := spy.writes(); len(got) != 1 || got[0] != want[0] {
			t.Errorf("recorded = %v, want %v (pre-footer title+content, plain concat)", got, want)
		}
	})

	t.Run("CreatePost records even when the refetch fails", func(t *testing.T) {
		c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case tokenPath:
				okToken(w)
			case "/api/submit":
				fmt.Fprint(w, `{"json":{"errors":[],"data":{"id":"np2"}}}`)
			default:
				http.NotFound(w, r) // refetch 404s — the submission still succeeded
			}
		})
		if _, err := c.CreatePost(context.Background(), "golang", "T", "C", true); err == nil {
			t.Fatal("expected refetch error")
		}
		if got := spy.writes(); len(got) != 1 {
			t.Errorf("recorded %d writes, want 1 (submission succeeded before refetch)", len(got))
		}
	})

	t.Run("CreatePost HTTP failure records nothing", func(t *testing.T) {
		c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case tokenPath:
				okToken(w)
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		})
		if _, err := c.CreatePost(context.Background(), "golang", "T", "C", true); err == nil {
			t.Fatal("expected error")
		}
		if got := spy.writes(); len(got) != 0 {
			t.Errorf("recorded %v, want none (failed write must not poison the window)", got)
		}
	})

	t.Run("CreatePost errors envelope records nothing", func(t *testing.T) {
		c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case tokenPath:
				okToken(w)
			case "/api/submit":
				fmt.Fprint(w, `{"json":{"errors":[["RATELIMIT","slow down","ratelimit"]],"data":{}}}`)
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.CreatePost(context.Background(), "golang", "T", "C", true); err == nil {
			t.Fatal("expected error")
		}
		if got := spy.writes(); len(got) != 0 {
			t.Errorf("recorded %v, want none", got)
		}
	})

	t.Run("ReplyToPost success records pre-footer content without subreddit", func(t *testing.T) {
		c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case tokenPath:
				okToken(w)
			case "/api/comment":
				fmt.Fprint(w, `{"json":{"errors":[],"data":{"things":[{"kind":"t1","data":{"id":"nc1","subreddit":"golang","permalink":"/p/"}}]}}}`)
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.ReplyToPost(context.Background(), "t1_parent", "Great post!"); err != nil {
			t.Fatal(err)
		}
		want := []recordedWrite{{"Great post!", ""}}
		if got := spy.writes(); len(got) != 1 || got[0] != want[0] {
			t.Errorf("recorded = %v, want %v", got, want)
		}
	})

	t.Run("ReplyToPost failures record nothing", func(t *testing.T) {
		payloads := map[string]string{
			"errors envelope": `{"json":{"errors":[["THREAD_LOCKED","locked","parent"]],"data":{}}}`,
			"unparseable":     `{"json":{"errors":[],"data":{}}}`,
		}
		for name, payload := range payloads {
			t.Run(name, func(t *testing.T) {
				c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case tokenPath:
						okToken(w)
					case "/api/comment":
						fmt.Fprint(w, payload)
					default:
						http.NotFound(w, r)
					}
				})
				if _, err := c.ReplyToPost(context.Background(), "t1_parent", "hi"); err == nil {
					t.Fatal("expected error")
				}
				if got := spy.writes(); len(got) != 0 {
					t.Errorf("recorded %v, want none", got)
				}
			})
		}
	})

	t.Run("EditPost success records the pre-footer text", func(t *testing.T) {
		c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case tokenPath:
				okToken(w)
			case "/api/editusertext":
				fmt.Fprint(w, `{"json":{"errors":[],"data":{}}}`)
			default:
				http.NotFound(w, r)
			}
		})
		if err := c.EditPost(context.Background(), "abc", "New text"); err != nil {
			t.Fatal(err)
		}
		want := []recordedWrite{{"New text", ""}}
		if got := spy.writes(); len(got) != 1 || got[0] != want[0] {
			t.Errorf("recorded = %v, want %v", got, want)
		}
	})

	t.Run("EditPost errors envelope records nothing", func(t *testing.T) {
		c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case tokenPath:
				okToken(w)
			case "/api/editusertext":
				fmt.Fprint(w, `{"json":{"errors":[["NOT_AUTHOR","not yours","thing_id"]],"data":{}}}`)
			default:
				http.NotFound(w, r)
			}
		})
		if err := c.EditPost(context.Background(), "abc", "New text"); err == nil {
			t.Fatal("expected error")
		}
		if got := spy.writes(); len(got) != 0 {
			t.Errorf("recorded %v, want none", got)
		}
	})

	t.Run("DeletePost never records (deletes exempt from safe mode)", func(t *testing.T) {
		c, spy := newSpyClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case tokenPath:
				okToken(w)
			case "/api/del":
				fmt.Fprint(w, `{}`)
			default:
				http.NotFound(w, r)
			}
		})
		if err := c.DeletePost(context.Background(), "abc"); err != nil {
			t.Fatal(err)
		}
		if got := spy.writes(); len(got) != 0 {
			t.Errorf("recorded %v, want none", got)
		}
	})
}
