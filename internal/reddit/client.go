// Package reddit is the Reddit API client: OAuth2 (client-credentials and
// password grants), lazy token refresh with single 401 retry, response
// caching, safe-mode write guards, and every public operation the MCP tools
// call. Behavior contract: .spec/client.md, as amended by .spec/decisions.md
// (thing-ID fixes §3, search t5/t2 parsing §4, write-access app-cred check
// §7, 30s token-expiry margin §9).
//
// All error message strings referenced in doc comments below are verbatim
// from the spec and are part of the observable contract.
package reddit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ngoldo/reddit-mcp-go/internal/cache"
	"github.com/ngoldo/reddit-mcp-go/internal/config"
	"github.com/ngoldo/reddit-mcp-go/internal/safemode"
)

// Base URLs (.spec/client.md §2, §3). TokenURL is ALWAYS www.reddit.com
// regardless of the configured base URL.
const (
	BaseURLOAuth  = "https://oauth.reddit.com"
	BaseURLPublic = "https://www.reddit.com"
	TokenURL      = "https://www.reddit.com/api/v1/access_token"
)

// tokenExpiryMargin is the early-refresh safety margin (.spec/decisions.md
// §9): the token is refreshed when within 30s of its expiry instant.
const tokenExpiryMargin = 30 * time.Second

// writeGuard is the safe-mode seam the client calls around guarded writes:
// EnforceWriteRateLimit + CheckDuplicateContent before the HTTP call, and
// RecordWrite after a successful API response (decisions §5 —
// record-on-success, so failed writes never poison the duplicate window or
// the rate-limit clock). *safemode.Guard satisfies it; tests may substitute
// a stub.
type writeGuard interface {
	EnforceWriteRateLimit(ctx context.Context) error
	CheckDuplicateContent(content, subreddit string) error
	RecordWrite(content, subreddit string)
}

// Client is the Reddit API client. One instance per process: main constructs
// one and hands it to the MCP server. Safe for concurrent use.
type Client struct {
	cfg        *config.Config
	httpClient *http.Client
	baseURL    string
	userAgent  string

	// tokenURL is the OAuth token endpoint (TokenURL in production);
	// unexported override point for httptest.
	tokenURL string
	// now is the injectable clock (time.Now in production).
	now func() time.Time

	// Auth state (.spec/client.md §3). Guarded by mu.
	mu            sync.Mutex
	accessToken   string
	tokenExpiry   time.Time // pre-request now + expires_in; refreshed within tokenExpiryMargin of this instant (decisions §9)
	authenticated bool

	cache *cache.ResponseCache // nil when caching disabled
	guard writeGuard
	// appendDisclosure applies the bot-disclosure footer
	// (safemode.AppendBotDisclosure over cfg.BotDisclosure in production;
	// injectable seam for tests).
	appendDisclosure func(content string) string
}

// New constructs a Client from the resolved configuration:
//
//   - baseURL: authenticated → oauth; anonymous → www; auto → oauth iff
//     HasCredentials, else www (.spec/client.md §2 determineBaseUrl).
//   - cache: constructed only when cfg.Cache.Enabled; when nil, makeRequest
//     is a raw passthrough.
//   - guard: always constructed (no-ops itself when safe mode is off).
func New(cfg *config.Config) *Client {
	c := &Client{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		userAgent:  cfg.UserAgent,
		tokenURL:   TokenURL,
		now:        time.Now,
		guard:      safemode.NewGuard(cfg.SafeMode),
	}
	c.appendDisclosure = func(content string) string {
		return safemode.AppendBotDisclosure(content, cfg.BotDisclosure)
	}
	switch cfg.AuthMode {
	case config.AuthModeAuthenticated:
		c.baseURL = BaseURLOAuth
	case config.AuthModeAnonymous:
		c.baseURL = BaseURLPublic
	default: // auto
		if cfg.HasCredentials {
			c.baseURL = BaseURLOAuth
		} else {
			c.baseURL = BaseURLPublic
		}
	}
	if cfg.Cache.Enabled {
		c.cache = cache.New(cache.Options{MaxBytes: cfg.Cache.MaxBytes})
	}
	return c
}

// CheckAuthentication verifies API connectivity at startup
// (.spec/client.md §2): if not yet authenticated, run authenticate() and
// return its error; otherwise return nil.
//
// QUIRK (intentional — decisions §15): in anonymous mode and credential-less
// auto mode, authenticate() succeeds WITHOUT contacting Reddit (graceful
// degradation), so this returns nil with no network I/O.
func (c *Client) CheckAuthentication(ctx context.Context) error {
	c.mu.Lock()
	authed := c.authenticated
	c.mu.Unlock()
	if !authed {
		return c.authenticate(ctx)
	}
	return nil
}

// GetUser fetches /user/{username}/about.json and maps it to User.
// Errors (verbatim): "Failed to get user info for {username}: HTTP {status}"
// on non-2xx; "Failed to get user info for {username}: {message}" on
// transport/parse failure.
func (c *Client) GetUser(ctx context.Context, username string) (User, error) {
	wrap := func(err error) error {
		return fmt.Errorf("Failed to get user info for %s: %s", username, err)
	}
	resp, err := c.makeRequest(ctx, http.MethodGet, "/user/"+username+"/about.json", nil)
	if err != nil {
		return User{}, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return User{}, fmt.Errorf("Failed to get user info for %s: HTTP %d", username, resp.StatusCode)
	}
	var envelope struct {
		Data wireUser `json:"data"`
	}
	if err := decodeBody(resp, &envelope); err != nil {
		return User{}, wrap(err)
	}
	d := envelope.Data
	return User{
		Name:         d.Name,
		ID:           d.ID,
		CommentKarma: d.CommentKarma,
		LinkKarma:    d.LinkKarma,
		TotalKarma:   d.totalKarma(),
		IsMod:        d.IsMod,
		IsGold:       d.IsGold,
		IsEmployee:   d.IsEmployee,
		CreatedUTC:   d.CreatedUTC,
		ProfileURL:   "https://reddit.com/user/" + d.Name,
	}, nil
}

// GetSubredditInfo fetches /r/{subredditName}/about.json.
// Errors: "Failed to get subreddit info for {subredditName}: HTTP {status}" /
// "Failed to get subreddit info for {subredditName}: {message}".
func (c *Client) GetSubredditInfo(ctx context.Context, subredditName string) (Subreddit, error) {
	wrap := func(err error) error {
		return fmt.Errorf("Failed to get subreddit info for %s: %s", subredditName, err)
	}
	resp, err := c.makeRequest(ctx, http.MethodGet, "/r/"+subredditName+"/about.json", nil)
	if err != nil {
		return Subreddit{}, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return Subreddit{}, fmt.Errorf("Failed to get subreddit info for %s: HTTP %d", subredditName, resp.StatusCode)
	}
	var envelope struct {
		Data wireSubredditResult `json:"data"`
	}
	if err := decodeBody(resp, &envelope); err != nil {
		return Subreddit{}, wrap(err)
	}
	d := envelope.Data
	return Subreddit{
		DisplayName:       d.DisplayName,
		Title:             d.Title,
		Description:       d.Description,
		PublicDescription: d.PublicDescription,
		Subscribers:       d.Subscribers,
		ActiveUserCount:   d.ActiveUserCount,
		CreatedUTC:        d.CreatedUTC,
		Over18:            d.Over18,
		SubredditType:     d.SubredditType,
		URL:               d.URL,
	}, nil
}

// GetTopPosts fetches /r/{subreddit}/top.json (or /top.json for the home
// feed when subreddit == "") with query t={timeFilter}&limit={limit}.
// NO kind filter — every listing child is parsed as a post.
// Errors: "Failed to get top posts: HTTP {status}" /
// "Failed to get top posts for {subreddit or \"home\"}: {message}".
func (c *Client) GetTopPosts(ctx context.Context, subreddit, timeFilter string, limit int) ([]Post, error) {
	label := subreddit
	if label == "" {
		label = "home"
	}
	wrap := func(err error) error {
		return fmt.Errorf("Failed to get top posts for %s: %s", label, err)
	}
	path := "/top.json"
	if subreddit != "" {
		path = "/r/" + subreddit + "/top.json"
	}
	path += "?t=" + url.QueryEscape(timeFilter) + "&limit=" + strconv.Itoa(limit)

	resp, err := c.makeRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return nil, fmt.Errorf("Failed to get top posts: HTTP %d", resp.StatusCode)
	}
	var listing wireListing
	if err := decodeBody(resp, &listing); err != nil {
		return nil, wrap(err)
	}
	posts := make([]Post, 0, len(listing.Data.Children))
	for _, child := range listing.Data.Children {
		post, err := parsePostData(child.Data)
		if err != nil {
			return nil, wrap(err)
		}
		posts = append(posts, post)
	}
	return posts, nil
}

// validBrowseSorts is the BrowseSubreddit sort whitelist (.spec/client.md §4).
var validBrowseSorts = []string{"hot", "new", "top", "rising", "controversial"}

// BrowseSubreddit fetches /r/{subreddit}/{sort}.json (or /{sort}.json for
// home). sort is re-validated against hot/new/top/rising/controversial
// (defense in depth) → error:
// `Invalid sort "{sort}". Valid options are: hot, new, top, rising, controversial`.
// Query: limit always; t={timeFilter} ONLY when sort is top or controversial.
// Errors: "Failed to browse r/{subreddit or \"home\"}: HTTP {status}" /
// "Failed to browse r/{subreddit or \"home\"} ({sort}): {message}".
func (c *Client) BrowseSubreddit(ctx context.Context, subreddit, sort, timeFilter string, limit int) ([]Post, error) {
	valid := false
	for _, s := range validBrowseSorts {
		if sort == s {
			valid = true
			break
		}
	}
	if !valid {
		return nil, fmt.Errorf("Invalid sort %q. Valid options are: %s", sort, strings.Join(validBrowseSorts, ", "))
	}

	label := subreddit
	if label == "" {
		label = "home"
	}
	wrap := func(err error) error {
		return fmt.Errorf("Failed to browse r/%s (%s): %s", label, sort, err)
	}

	path := "/" + sort + ".json"
	if subreddit != "" {
		path = "/r/" + subreddit + "/" + sort + ".json"
	}
	path += "?limit=" + strconv.Itoa(limit)
	if sort == "top" || sort == "controversial" {
		path += "&t=" + url.QueryEscape(timeFilter)
	}

	resp, err := c.makeRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return nil, fmt.Errorf("Failed to browse r/%s: HTTP %d", label, resp.StatusCode)
	}
	var listing wireListing
	if err := decodeBody(resp, &listing); err != nil {
		return nil, wrap(err)
	}
	posts := make([]Post, 0, len(listing.Data.Children))
	for _, child := range listing.Data.Children {
		post, err := parsePostData(child.Data)
		if err != nil {
			return nil, wrap(err)
		}
		posts = append(posts, post)
	}
	return posts, nil
}

// GetPost fetches a single post.
//
// subreddit != "": GET /r/{subreddit}/comments/{postID}.json — response is a
// 2-element array; parse json[0].data.children[0].data.
// subreddit == "": GET /api/info.json?id=t3_{postID} — empty children →
// error "Post with ID {postID} not found".
//
// FIX (decisions §3): a leading "t3_" on postID is stripped before
// interpolation instead of yielding t3_t3_… on the info path.
// Errors: "Failed to get post with ID {postID}: HTTP {status}" /
// "Failed to get post with ID {postID}: {message}".
func (c *Client) GetPost(ctx context.Context, postID, subreddit string) (Post, error) {
	wrap := func(err error) error {
		return fmt.Errorf("Failed to get post with ID %s: %s", postID, err)
	}
	id := StripPostPrefix(postID)

	var path string
	if subreddit != "" {
		path = "/r/" + subreddit + "/comments/" + id + ".json"
	} else {
		path = "/api/info.json?id=t3_" + url.QueryEscape(id)
	}
	resp, err := c.makeRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return Post{}, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return Post{}, fmt.Errorf("Failed to get post with ID %s: HTTP %d", postID, resp.StatusCode)
	}

	if subreddit != "" {
		var pages []wireListing
		if err := decodeBody(resp, &pages); err != nil {
			return Post{}, wrap(err)
		}
		if len(pages) == 0 || len(pages[0].Data.Children) == 0 {
			return Post{}, wrap(errors.New("no post data in response"))
		}
		post, err := parsePostData(pages[0].Data.Children[0].Data)
		if err != nil {
			return Post{}, wrap(err)
		}
		return post, nil
	}

	var listing wireListing
	if err := decodeBody(resp, &listing); err != nil {
		return Post{}, wrap(err)
	}
	if len(listing.Data.Children) == 0 {
		return Post{}, fmt.Errorf("Post with ID %s not found", postID)
	}
	post, err := parsePostData(listing.Data.Children[0].Data)
	if err != nil {
		return Post{}, wrap(err)
	}
	return post, nil
}

// GetTrendingSubreddits fetches /subreddits/popular.json?limit={limit} and
// returns the display_name of each child. The MCP tool calls it with
// limit = 5 and exposes no limit parameter.
// Errors: "Failed to get trending subreddits: HTTP {status}" /
// "Failed to get trending subreddits: {message}".
func (c *Client) GetTrendingSubreddits(ctx context.Context, limit int) ([]string, error) {
	wrap := func(err error) error {
		return fmt.Errorf("Failed to get trending subreddits: %s", err)
	}
	resp, err := c.makeRequest(ctx, http.MethodGet, "/subreddits/popular.json?limit="+strconv.Itoa(limit), nil)
	if err != nil {
		return nil, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return nil, fmt.Errorf("Failed to get trending subreddits: HTTP %d", resp.StatusCode)
	}
	var listing wireListing
	if err := decodeBody(resp, &listing); err != nil {
		return nil, wrap(err)
	}
	names := make([]string, 0, len(listing.Data.Children))
	for _, child := range listing.Data.Children {
		var data struct {
			DisplayName string `json:"display_name"`
		}
		if err := unmarshalRaw(child.Data, &data); err != nil {
			return nil, wrap(err)
		}
		names = append(names, data.DisplayName)
	}
	return names, nil
}

// CreatePost submits a new post (.spec/client.md §4 createPost):
//
//  1. validateWriteAccess → 2. guard.EnforceWriteRateLimit →
//  3. guard.CheckDuplicateContent(title+content, subreddit) (plain concat,
//     no separator) → 4. footer appended to content ONLY when isSelf →
//  5. POST /api/submit form: sr, kind=self|link, title, text|url, api_type=json →
//  6. on a 2xx response with a clean errors envelope,
//     guard.RecordWrite(title+content, subreddit) commits the dedup hash and
//     rate-limit stamp (decisions §5 — failed submissions never poison the
//     window).
//
// Errors: "Failed to create post: HTTP {status}"; non-empty errors envelope →
// "Reddit API errors: {messages joined \", \"}"; missing id →
// "No post ID returned from Reddit". Post id = json.json.data.id, falling
// back to data.name with "t3_" stripped. On success the post is RE-FETCHED
// via GetPost(postID, subreddit) and that parsed Post is returned (a refetch
// failure does not undo the RecordWrite — the submission already succeeded).
func (c *Client) CreatePost(ctx context.Context, subreddit, title, content string, isSelf bool) (Post, error) {
	if err := c.validateWriteAccess(); err != nil {
		return Post{}, err
	}
	if err := c.guard.EnforceWriteRateLimit(ctx); err != nil {
		return Post{}, err
	}
	if err := c.guard.CheckDuplicateContent(title+content, subreddit); err != nil {
		return Post{}, err
	}

	finalContent := content
	kind := "link"
	if isSelf {
		finalContent = c.appendDisclosure(content)
		kind = "self"
	}
	form := url.Values{}
	form.Set("sr", subreddit)
	form.Set("kind", kind)
	form.Set("title", title)
	if isSelf {
		form.Set("text", finalContent)
	} else {
		form.Set("url", finalContent)
	}
	form.Set("api_type", "json")

	resp, err := c.makeRequest(ctx, http.MethodPost, "/api/submit", form)
	if err != nil {
		return Post{}, err
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return Post{}, fmt.Errorf("Failed to create post: HTTP %d", resp.StatusCode)
	}
	var envelope apiEnvelope
	if err := decodeBody(resp, &envelope); err != nil {
		return Post{}, err
	}
	if err := envelope.redditAPIErrors(); err != nil {
		return Post{}, err
	}
	// The submission succeeded — commit the dedup hash + rate-limit stamp
	// (decisions §5) before the refetch, whose failure wouldn't undo it.
	c.guard.RecordWrite(title+content, subreddit)

	postID := envelope.JSON.Data.ID
	if postID == "" && envelope.JSON.Data.Name != "" {
		postID = strings.TrimPrefix(envelope.JSON.Data.Name, "t3_")
	}
	if postID == "" {
		return Post{}, errors.New("No post ID returned from Reddit")
	}
	return c.GetPost(ctx, postID, subreddit)
}

// CheckPostExists reports whether GET /api/info.json?id=t3_{postID} returns
// a non-empty children array. NEVER errors: any HTTP failure or transport
// error yields false. A leading "t3_" is stripped before interpolation
// (decisions §3 — never double-prefix); in-package callers already pass a
// bare id.
func (c *Client) CheckPostExists(ctx context.Context, postID string) bool {
	id := StripPostPrefix(postID)
	resp, err := c.makeRequest(ctx, http.MethodGet, "/api/info.json?id=t3_"+url.QueryEscape(id), nil)
	if err != nil {
		return false
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return false
	}
	var listing wireListing
	if err := decodeBody(resp, &listing); err != nil {
		return false
	}
	return len(listing.Data.Children) > 0
}

// ReplyToPost posts a comment reply (.spec/client.md §4 replyToPost):
//
//  1. validateWriteAccess → rate limit → CheckDuplicateContent(content, "")
//     → footer appended (always).
//  2. fullThingID = NormalizePostThingID(postID).
//  3. Preflight ONLY when !strings.HasPrefix(postID, "t1_"):
//     CheckPostExists(StripPostPrefix(postID)); missing → error
//     "Post with ID {postID} does not exist or is not accessible".
//  4. POST /api/comment form: thing_id, text, api_type=json.
//  5. On success (things[0] present), guard.RecordWrite(content, "") commits
//     the dedup hash and rate-limit stamp (decisions §5).
//
// Result on success is SYNTHESIZED: id from response things[0],
// Author = cfg.Username (or "[unknown]" when empty), Body = the ORIGINAL
// content argument (pre-footer), Score 1, Controversiality 0,
// Subreddit/Permalink from response, SubmissionTitle = link_title (or "" when absent),
// CreatedUTC = client clock now, Edited false, IsSubmitter false.
// Errors: "Failed to reply: HTTP {status}"; errors envelope →
// "Reddit API errors: …"; unparseable → "Failed to parse reply response".
func (c *Client) ReplyToPost(ctx context.Context, postID, content string) (Comment, error) {
	if err := c.validateWriteAccess(); err != nil {
		return Comment{}, err
	}
	if err := c.guard.EnforceWriteRateLimit(ctx); err != nil {
		return Comment{}, err
	}
	if err := c.guard.CheckDuplicateContent(content, ""); err != nil {
		return Comment{}, err
	}
	finalContent := c.appendDisclosure(content)
	fullThingID := NormalizePostThingID(postID)

	if !strings.HasPrefix(postID, "t1_") {
		if !c.CheckPostExists(ctx, StripPostPrefix(postID)) {
			return Comment{}, fmt.Errorf("Post with ID %s does not exist or is not accessible", postID)
		}
	}

	form := url.Values{}
	form.Set("thing_id", fullThingID)
	form.Set("text", finalContent)
	form.Set("api_type", "json")

	resp, err := c.makeRequest(ctx, http.MethodPost, "/api/comment", form)
	if err != nil {
		return Comment{}, err
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return Comment{}, fmt.Errorf("Failed to reply: HTTP %d", resp.StatusCode)
	}
	var envelope apiEnvelope
	if err := decodeBody(resp, &envelope); err != nil {
		return Comment{}, err
	}

	// Branch order matters (.spec/client.md §4): things first, then errors,
	// then the parse-failure fallback.
	if things := envelope.JSON.Data.Things; len(things) > 0 {
		// The reply succeeded — commit the dedup hash + rate-limit stamp
		// (decisions §5). Hash input is the pre-footer content (decisions §6).
		c.guard.RecordWrite(content, "")
		author := c.cfg.Username
		if author == "" {
			author = "[unknown]"
		}
		return Comment{
			ID:               things[0].Data.ID,
			Author:           author,
			Body:             content, // original, pre-footer
			Score:            1,
			Controversiality: 0,
			Subreddit:        things[0].Data.Subreddit,
			SubmissionTitle:  strPtrOr(things[0].Data.LinkTitle, ""),
			CreatedUTC:       float64(c.now().UnixMilli()) / 1000,
			Edited:           false,
			IsSubmitter:      false,
			Permalink:        things[0].Data.Permalink,
		}, nil
	}
	if err := envelope.redditAPIErrors(); err != nil {
		return Comment{}, err
	}
	return Comment{}, errors.New("Failed to parse reply response")
}

// DeletePost deletes a thing (.spec/client.md §4 deletePost).
// validateWriteAccess ONLY — no rate limit, no duplicate check, no footer.
// fullThingID = NormalizePostThingID(thingID). POST /api/del form id=… (no
// api_type, no errors-envelope parsing). Non-2xx: read body text, log to
// stderr "[Reddit API] Delete failed: {status} {statusText}" and
// "[Reddit API] Error response: {errorText}", error "HTTP {status}: {errorText}".
// Success logs "[Reddit API] Successfully deleted {fullThingID}". Reddit
// returns ok even for nonexistent ids — no existence verification.
func (c *Client) DeletePost(ctx context.Context, thingID string) error {
	if err := c.validateWriteAccess(); err != nil {
		return err
	}
	fullThingID := NormalizePostThingID(thingID)

	form := url.Values{}
	form.Set("id", fullThingID)
	resp, err := c.makeRequest(ctx, http.MethodPost, "/api/del", form)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[Reddit API] Delete exception:", err)
		return err
	}
	defer resp.Body.Close()
	if !is2xx(resp.StatusCode) {
		errorText, _ := io.ReadAll(resp.Body)
		fmt.Fprintf(os.Stderr, "[Reddit API] Delete failed: %d %s\n", resp.StatusCode, http.StatusText(resp.StatusCode))
		fmt.Fprintf(os.Stderr, "[Reddit API] Error response: %s\n", errorText)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errorText)
	}
	fmt.Fprintf(os.Stderr, "[Reddit API] Successfully deleted %s\n", fullThingID)
	return nil
}

// DeleteComment normalizes thingID to a t1_ fullname and delegates to
// DeletePost (which preserves the t1_ prefix).
//
// FIX (decisions §3): a "t3_"-prefixed input is rejected with a clear error
// instead of producing the broken id "t1_t3_…".
func (c *Client) DeleteComment(ctx context.Context, thingID string) error {
	id, err := commentThingID(thingID)
	if err != nil {
		return err
	}
	return c.DeletePost(ctx, id)
}

// EditPost edits a thing's self-text (.spec/client.md §4 editPost):
// validateWriteAccess → rate limit → CheckDuplicateContent(newText, "") →
// footer appended (always) → fullThingID = NormalizePostThingID(thingID) →
// POST /api/editusertext form: thing_id, text, api_type=json → on a 2xx
// response with a clean errors envelope, RecordWrite(newText, "") commits the
// dedup hash and rate-limit stamp (decisions §5).
// Errors: "Failed to edit: HTTP {status}"; errors envelope →
// "Reddit API errors: …".
func (c *Client) EditPost(ctx context.Context, thingID, newText string) error {
	if err := c.validateWriteAccess(); err != nil {
		return err
	}
	if err := c.guard.EnforceWriteRateLimit(ctx); err != nil {
		return err
	}
	if err := c.guard.CheckDuplicateContent(newText, ""); err != nil {
		return err
	}
	finalText := c.appendDisclosure(newText)
	fullThingID := NormalizePostThingID(thingID)

	form := url.Values{}
	form.Set("thing_id", fullThingID)
	form.Set("text", finalText)
	form.Set("api_type", "json")

	resp, err := c.makeRequest(ctx, http.MethodPost, "/api/editusertext", form)
	if err != nil {
		return err
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return fmt.Errorf("Failed to edit: HTTP %d", resp.StatusCode)
	}
	var envelope apiEnvelope
	if err := decodeBody(resp, &envelope); err != nil {
		return err
	}
	if err := envelope.redditAPIErrors(); err != nil {
		return err
	}
	// The edit succeeded — commit the dedup hash + rate-limit stamp
	// (decisions §5). Hash input is the pre-footer text (decisions §6).
	c.guard.RecordWrite(newText, "")
	return nil
}

// EditComment normalizes thingID to a t1_ fullname and delegates to EditPost
// (all guards and the footer apply via the delegation).
//
// FIX (decisions §3): a "t3_"-prefixed input is rejected with a clear error
// instead of producing the broken id "t1_t3_…".
func (c *Client) EditComment(ctx context.Context, thingID, newText string) error {
	id, err := commentThingID(thingID)
	if err != nil {
		return err
	}
	return c.EditPost(ctx, id, newText)
}

// SearchReddit searches Reddit (.spec/client.md §4 searchReddit, as amended
// by decisions §4). Endpoint: /r/{opts.Subreddit}/search.json when
// opts.Subreddit != "" else /search.json. Query: q, sort, t, limit, type,
// plus restrict_sr=true only when a subreddit is given.
//
// FIX (decisions §4): instead of filtering to kind == "t3" (which made
// type=sr/user searches always empty), t5 and t2 children are parsed too and
// mapped into Post:
//
//	t5 (subreddit): ID=id, Title=title, Subreddit=display_name,
//	  Selftext=public_description, Score=subscribers, Over18=over18,
//	  Permalink=url, URL="https://reddit.com"+url, CreatedUTC=created_utc.
//	t2 (user): ID=id, Title=name, Author=name,
//	  Score=total_karma when present else comment_karma+link_karma,
//	  Permalink="/user/"+name, URL="https://reddit.com/user/"+name,
//	  CreatedUTC=created_utc.
//
// Every parsed result carries Post.Kind ("t3"/"t5"/"t2") so the tool layer
// can render each child by its ACTUAL kind even if Reddit mixes kinds in a
// single listing (e.g. a t3 child in a type=sr response).
//
// type=link behavior is unchanged (t3 → parsePostData). Other kinds are
// skipped. Errors: "Failed to search Reddit: HTTP {status}" /
// "Failed to search Reddit for: {query}: {message}".
func (c *Client) SearchReddit(ctx context.Context, query string, opts SearchOptions) ([]Post, error) {
	wrap := func(err error) error {
		return fmt.Errorf("Failed to search Reddit for: %s: %s", query, err)
	}
	sort := opts.Sort
	if sort == "" {
		sort = "relevance"
	}
	timeFilter := opts.TimeFilter
	if timeFilter == "" {
		timeFilter = "all"
	}
	limit := opts.Limit
	if limit == 0 {
		limit = 25
	}
	searchType := opts.Type
	if searchType == "" {
		searchType = "link"
	}

	path := "/search.json"
	if opts.Subreddit != "" {
		path = "/r/" + opts.Subreddit + "/search.json"
	}
	path += "?q=" + url.QueryEscape(query) +
		"&sort=" + url.QueryEscape(sort) +
		"&t=" + url.QueryEscape(timeFilter) +
		"&limit=" + strconv.Itoa(limit) +
		"&type=" + url.QueryEscape(searchType)
	if opts.Subreddit != "" {
		path += "&restrict_sr=true"
	}

	resp, err := c.makeRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return nil, fmt.Errorf("Failed to search Reddit: HTTP %d", resp.StatusCode)
	}
	var listing wireListing
	if err := decodeBody(resp, &listing); err != nil {
		return nil, wrap(err)
	}

	posts := make([]Post, 0, len(listing.Data.Children))
	for _, child := range listing.Data.Children {
		switch child.Kind {
		case "t3":
			post, err := parsePostData(child.Data)
			if err != nil {
				return nil, wrap(err)
			}
			post.Kind = "t3"
			posts = append(posts, post)
		case "t5":
			var w wireSubredditResult
			if err := unmarshalRaw(child.Data, &w); err != nil {
				return nil, wrap(err)
			}
			posts = append(posts, Post{
				Kind:       "t5",
				ID:         w.ID,
				Title:      w.Title,
				Subreddit:  w.DisplayName,
				Selftext:   w.PublicDescription,
				URL:        "https://reddit.com" + w.URL,
				Score:      w.Subscribers,
				CreatedUTC: w.CreatedUTC,
				Over18:     w.Over18,
				Permalink:  w.URL,
			})
		case "t2":
			var w wireUser
			if err := unmarshalRaw(child.Data, &w); err != nil {
				return nil, wrap(err)
			}
			posts = append(posts, Post{
				Kind:       "t2",
				ID:         w.ID,
				Title:      w.Name,
				Author:     w.Name,
				URL:        "https://reddit.com/user/" + w.Name,
				Score:      w.totalKarma(),
				CreatedUTC: w.CreatedUTC,
				Permalink:  "/user/" + w.Name,
			})
		}
	}
	return posts, nil
}

// GetPostComments fetches a post plus its flattened comment tree
// (.spec/client.md §4 getPostComments, .spec/formatters.md §4):
// GET /r/{subreddit}/comments/{postID}.json?sort={sort}&limit={limit}.
// Tree walk is depth-first PRE-ORDER from json[1].data.children at depth 0,
// skipping kind != "t1" (drops "more" stubs — no /api/morechildren) and
// comments with an absent body. replies is "" (string) for none — recurse
// only into non-string listing objects. SubmissionTitle = the parent post's
// title for ALL comments. No client-side limit truncation.
// FIX (decisions §3): a leading "t3_" on postID is stripped.
// Errors: "Failed to get comments: HTTP {status}" /
// "Failed to get comments for post {postID}: {message}".
func (c *Client) GetPostComments(ctx context.Context, postID, subreddit string, opts PostCommentsOptions) (PostComments, error) {
	wrap := func(err error) error {
		return fmt.Errorf("Failed to get comments for post %s: %s", postID, err)
	}
	sort := opts.Sort
	if sort == "" {
		sort = "best"
	}
	limit := opts.Limit
	if limit == 0 {
		limit = 100
	}
	id := StripPostPrefix(postID)
	path := "/r/" + subreddit + "/comments/" + id + ".json?sort=" + url.QueryEscape(sort) + "&limit=" + strconv.Itoa(limit)

	resp, err := c.makeRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return PostComments{}, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return PostComments{}, fmt.Errorf("Failed to get comments: HTTP %d", resp.StatusCode)
	}
	var pages []wireListing
	if err := decodeBody(resp, &pages); err != nil {
		return PostComments{}, wrap(err)
	}
	if len(pages) < 2 || len(pages[0].Data.Children) == 0 {
		return PostComments{}, wrap(errors.New("no post data in response"))
	}
	post, err := parsePostData(pages[0].Data.Children[0].Data)
	if err != nil {
		return PostComments{}, wrap(err)
	}
	comments, err := flattenCommentTree(pages[1].Data.Children, 0, post.Title, nil)
	if err != nil {
		return PostComments{}, wrap(err)
	}
	return PostComments{Post: post, Comments: comments}, nil
}

// GetUserPosts fetches /user/{username}/submitted.json?sort=&t=&limit= (all
// three always sent), filters children to kind == "t3", parses as posts.
// Errors: "Failed to get posts for user {username}: HTTP {status}" /
// "Failed to get posts for user {username}: {message}".
func (c *Client) GetUserPosts(ctx context.Context, username string, opts UserPostsOptions) ([]Post, error) {
	wrap := func(err error) error {
		return fmt.Errorf("Failed to get posts for user %s: %s", username, err)
	}
	sort, timeFilter, limit := userListingDefaults(opts.Sort, opts.TimeFilter, opts.Limit)
	path := "/user/" + username + "/submitted.json?sort=" + url.QueryEscape(sort) +
		"&t=" + url.QueryEscape(timeFilter) + "&limit=" + strconv.Itoa(limit)

	resp, err := c.makeRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return nil, fmt.Errorf("Failed to get posts for user %s: HTTP %d", username, resp.StatusCode)
	}
	var listing wireListing
	if err := decodeBody(resp, &listing); err != nil {
		return nil, wrap(err)
	}
	posts := make([]Post, 0, len(listing.Data.Children))
	for _, child := range listing.Data.Children {
		if child.Kind != "t3" {
			continue
		}
		post, err := parsePostData(child.Data)
		if err != nil {
			return nil, wrap(err)
		}
		posts = append(posts, post)
	}
	return posts, nil
}

// GetUserComments fetches /user/{username}/comments.json?sort=&t=&limit=,
// filters to kind == "t1". Body = body (or "" when absent); SubmissionTitle =
// link_title (or "" when absent); Depth/ParentID left zero.
// Errors: "Failed to get comments for user {username}: HTTP {status}" /
// "Failed to get comments for user {username}: {message}".
func (c *Client) GetUserComments(ctx context.Context, username string, opts UserCommentsOptions) ([]Comment, error) {
	wrap := func(err error) error {
		return fmt.Errorf("Failed to get comments for user %s: %s", username, err)
	}
	sort, timeFilter, limit := userListingDefaults(opts.Sort, opts.TimeFilter, opts.Limit)
	path := "/user/" + username + "/comments.json?sort=" + url.QueryEscape(sort) +
		"&t=" + url.QueryEscape(timeFilter) + "&limit=" + strconv.Itoa(limit)

	resp, err := c.makeRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, wrap(err)
	}
	if !is2xx(resp.StatusCode) {
		drainClose(resp)
		return nil, fmt.Errorf("Failed to get comments for user %s: HTTP %d", username, resp.StatusCode)
	}
	var listing wireListing
	if err := decodeBody(resp, &listing); err != nil {
		return nil, wrap(err)
	}
	comments := make([]Comment, 0, len(listing.Data.Children))
	for _, child := range listing.Data.Children {
		if child.Kind != "t1" {
			continue
		}
		var wc wireComment
		if err := unmarshalRaw(child.Data, &wc); err != nil {
			return nil, wrap(err)
		}
		body, _ := bodyString(wc.Body) // absent body maps to "" here
		comments = append(comments, Comment{
			ID:               wc.ID,
			Author:           wc.Author,
			Body:             body,
			Score:            wc.Score,
			Controversiality: wc.Controversiality,
			Subreddit:        wc.Subreddit,
			SubmissionTitle:  strPtrOr(wc.LinkTitle, ""),
			CreatedUTC:       wc.CreatedUTC,
			Edited:           bool(wc.Edited),
			IsSubmitter:      wc.IsSubmitter,
			Permalink:        wc.Permalink,
		})
	}
	return comments, nil
}

// ---------------------------------------------------------------------------
// Internal helpers (unexported; implementers may reshape freely).
// ---------------------------------------------------------------------------

// requiresAuth is the per-request predicate (.spec/client.md §2):
// authMode == authenticated || (authMode == auto && HasCredentials).
func (c *Client) requiresAuth() bool {
	return c.cfg.AuthMode == config.AuthModeAuthenticated ||
		(c.cfg.AuthMode == config.AuthModeAuto && c.cfg.HasCredentials)
}

// tokenValid reports whether the stored token can still be used: set,
// flagged authenticated, and more than tokenExpiryMargin from expiry
// (decisions §9). Callers must hold c.mu.
func (c *Client) tokenValidLocked() bool {
	return c.authenticated && c.accessToken != "" && c.now().Add(tokenExpiryMargin).Before(c.tokenExpiry)
}

// authenticate performs the OAuth2 token request (.spec/client.md §3).
// Pre-flight branching IN ORDER: anonymous → authenticated=false, nil;
// authenticated && !HasCredentials → error "Authenticated mode requires
// REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET"; auto && !HasCredentials →
// authenticated=false, nil; token still valid (more than 30s from expiry,
// decisions §9) → nil.
// POST tokenURL, Basic auth (clientID:clientSecret), form grant_type=password
// (+username,password) when BOTH user creds are non-empty else
// client_credentials. Non-2xx → "Authentication failed: {status} {statusText
// or \"Unknown Error\"}". Success stores accessToken, tokenExpiry =
// pre-request now + expires_in, authenticated = true.
func (c *Client) authenticate(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case c.cfg.AuthMode == config.AuthModeAnonymous:
		c.authenticated = false
		return nil
	case c.cfg.AuthMode == config.AuthModeAuthenticated && !c.cfg.HasCredentials:
		return errors.New("Authenticated mode requires REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET")
	case c.cfg.AuthMode == config.AuthModeAuto && !c.cfg.HasCredentials:
		c.authenticated = false
		return nil
	}
	if c.accessToken != "" && c.now().Add(tokenExpiryMargin).Before(c.tokenExpiry) {
		return nil
	}

	requestStart := c.now() // pre-request clock: slightly conservative expiry

	form := url.Values{}
	if c.cfg.Username != "" && c.cfg.Password != "" {
		form.Set("grant_type", "password")
		form.Set("username", c.cfg.Username)
		form.Set("password", c.cfg.Password)
	} else {
		form.Set("grant_type", "client_credentials")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(c.cfg.ClientID, c.cfg.ClientSecret)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer drainClose(resp)
	if !is2xx(resp.StatusCode) {
		statusText := http.StatusText(resp.StatusCode)
		if statusText == "" {
			statusText = "Unknown Error"
		}
		return fmt.Errorf("Authentication failed: %d %s", resp.StatusCode, statusText)
	}
	var data struct {
		AccessToken string  `json:"access_token"`
		ExpiresIn   float64 `json:"expires_in"`
	}
	if err := decodeInto(resp.Body, &data); err != nil {
		return err
	}
	c.accessToken = data.AccessToken
	c.tokenExpiry = requestStart.Add(time.Duration(data.ExpiresIn * float64(time.Second)))
	c.authenticated = true
	return nil
}

// makeRequest is the single choke point for every API call
// (.spec/client.md §7). url = baseURL + path (path includes the query).
// Order: (1) cache lookup for enabled-cache GETs — hit returns a synthesized
// response, BEFORE any auth work; (2) lazy auth when requiresAuth and token
// expired/missing; (3) headers: User-Agent always, Bearer when requiresAuth
// and token set; (4) do request; (5) on 401 while authenticated:
// re-authenticate once, retry once, return retry UNCACHED; (6) successful
// (2xx) cacheable responses are stored (body text + status) and returned
// re-wrapped. form non-nil means a urlencoded POST body.
func (c *Client) makeRequest(ctx context.Context, method, path string, form url.Values) (*http.Response, error) {
	if method == "" {
		method = http.MethodGet
	}
	method = strings.ToUpper(method)
	fullURL := c.baseURL + path
	cacheable := c.cache != nil && method == http.MethodGet

	if cacheable {
		if hit, ok := c.cache.Get(fullURL); ok {
			return synthesizeResponse(hit.Body, hit.Status), nil
		}
	}

	if c.requiresAuth() {
		c.mu.Lock()
		needAuth := !c.tokenValidLocked()
		c.mu.Unlock()
		if needAuth {
			if err := c.authenticate(ctx); err != nil {
				return nil, err
			}
		}
	}

	resp, err := c.doRequest(ctx, method, fullURL, form)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	wasAuthenticated := c.authenticated
	c.mu.Unlock()
	if resp.StatusCode == http.StatusUnauthorized && wasAuthenticated {
		drainClose(resp)
		if err := c.authenticate(ctx); err != nil {
			return nil, err
		}
		// Retry exactly once; the retry response is returned as-is and is
		// NEVER cached (.spec/client.md §7).
		return c.doRequest(ctx, method, fullURL, form)
	}

	if cacheable && is2xx(resp.StatusCode) {
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		c.cache.Set(fullURL, string(body), resp.StatusCode)
		// A body can only be consumed once — re-wrap the text.
		return synthesizeResponse(string(body), resp.StatusCode), nil
	}
	return resp, nil
}

// doRequest builds and executes one HTTP request: User-Agent always,
// urlencoded form body for non-nil form, Bearer token when requiresAuth and
// a token is stored.
func (c *Client) doRequest(ctx context.Context, method, fullURL string, form url.Values) (*http.Response, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if c.requiresAuth() {
		c.mu.Lock()
		token := c.accessToken
		c.mu.Unlock()
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	return c.httpClient.Do(req)
}

// validateWriteAccess (.spec/client.md §6 layer 2, as amended by decisions
// §7): when cfg.Username or cfg.Password is empty — anonymous mode → error
// "Write operations not available in anonymous mode. Set REDDIT_USERNAME,
// REDDIT_PASSWORD and use 'auto' or 'authenticated' mode."; otherwise →
// error "Write operations require REDDIT_USERNAME and REDDIT_PASSWORD".
// FIX (decisions §7): app credentials are ALSO required in any mode — without
// them a clear error is returned rather than attempting an opaque
// unauthenticated POST.
func (c *Client) validateWriteAccess() error {
	if c.cfg.Username == "" || c.cfg.Password == "" {
		if c.cfg.AuthMode == config.AuthModeAnonymous {
			return errors.New("Write operations not available in anonymous mode. Set REDDIT_USERNAME, REDDIT_PASSWORD and use 'auto' or 'authenticated' mode.")
		}
		return errors.New("Write operations require REDDIT_USERNAME and REDDIT_PASSWORD")
	}
	if !c.cfg.HasCredentials {
		return errors.New("Write operations require REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET (Reddit app credentials) in addition to REDDIT_USERNAME and REDDIT_PASSWORD")
	}
	return nil
}

// commentThingID normalizes a comment id for the comment write ops
// (decisions §3): bare ids get "t1_", "t1_"-prefixed ids pass through, and a
// "t3_"-prefixed id is rejected with a clear error rather than producing the
// broken fullname "t1_t3_…".
func commentThingID(id string) (string, error) {
	if strings.HasPrefix(id, "t3_") {
		return "", fmt.Errorf("Invalid comment ID %q: \"t3_\" is a post ID prefix. Provide a bare comment ID or one prefixed with \"t1_\".", id)
	}
	return NormalizeCommentThingID(id), nil
}

// userListingDefaults applies the shared GetUserPosts/GetUserComments
// client-level defaults: sort "new", t "all", limit 25.
func userListingDefaults(sort, timeFilter string, limit int) (string, string, int) {
	if sort == "" {
		sort = "new"
	}
	if timeFilter == "" {
		timeFilter = "all"
	}
	if limit == 0 {
		limit = 25
	}
	return sort, timeFilter, limit
}

// synthesizeResponse re-wraps a cached (or freshly stored) body as a
// readable *http.Response. Headers and status text are NOT preserved —
// status code and body only (.spec/client.md §7, quirk 9).
func synthesizeResponse(body string, status int) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// is2xx reports whether status is in the success range (200-299).
func is2xx(status int) bool {
	return status >= 200 && status < 300
}

// drainClose discards any unread body and closes it so the underlying
// connection can be reused.
func drainClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}
