package server

// Tool-layer tests. Scope: everything testable WITHOUT a live (or fully
// implemented) reddit.Client — handler pre-checks (write gate, argument
// validation, decisions §3 thing-ID guards), the test_connection
// template, the pure rendering helpers, and the bearer-gate middleware
// (decisions §24 added coverage). Template assembly that goes through the
// internal/format stubs is exercised at integration.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ngoldo/reddit-mcp-go/internal/config"
	"github.com/ngoldo/reddit-mcp-go/internal/reddit"
)

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	if len(res.Content) != 1 {
		t.Fatalf("want exactly 1 content block, got %d", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("want *mcp.TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

// ---------------------------------------------------------------------------
// test_connection (.spec/tools.md §2.1) — verbatim template.
// ---------------------------------------------------------------------------

func TestTestConnection(t *testing.T) {
	tests := []struct {
		name       string
		client     *reddit.Client
		writeCreds bool
		want       string
	}{
		{
			name:       "initialized with write access",
			client:     &reddit.Client{},
			writeCreds: true,
			want: `Reddit MCP Server Status:
- Server: ✓ Running
- Reddit Client: ✓ Initialized
- Write Access: ✓ Available
- Version: 1.4.8

Ready to handle Reddit API requests!`,
		},
		{
			name:       "initialized read-only",
			client:     &reddit.Client{},
			writeCreds: false,
			want: `Reddit MCP Server Status:
- Server: ✓ Running
- Reddit Client: ✓ Initialized
- Write Access: ✗ Read-only mode
- Version: 1.4.8

Ready to handle Reddit API requests!`,
		},
		{
			name:       "not initialized read-only",
			client:     nil,
			writeCreds: false,
			want: `Reddit MCP Server Status:
- Server: ✓ Running
- Reddit Client: ✗ Not initialized
- Write Access: ✗ Read-only mode
- Version: 1.4.8

Ready to handle Reddit API requests!`,
		},
		{
			name:       "not initialized with write creds",
			client:     nil,
			writeCreds: true,
			want: `Reddit MCP Server Status:
- Server: ✓ Running
- Reddit Client: ✗ Not initialized
- Write Access: ✓ Available
- Version: 1.4.8

Ready to handle Reddit API requests!`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &handlers{
				cfg:    &config.Config{Version: "1.4.8", WriteCredsConfigured: tt.writeCreds},
				client: tt.client,
			}
			res, _, err := h.testConnection(context.Background(), nil, TestConnectionArgs{})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := resultText(t, res); got != tt.want {
				t.Errorf("output mismatch:\ngot:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Layer-1 write gate (.spec/tools.md §2.11–2.16, .spec/client.md §6).
// ---------------------------------------------------------------------------

// writeToolCalls invokes each of the 6 write tools with benign arguments.
var writeToolCalls = []struct {
	name string
	call func(h *handlers) error
}{
	{"create_post", func(h *handlers) error {
		_, _, err := h.createPost(context.Background(), nil, CreatePostArgs{Subreddit: "test", Title: "t", Content: "c", IsSelf: true})
		return err
	}},
	{"reply_to_post", func(h *handlers) error {
		_, _, err := h.replyToPost(context.Background(), nil, ReplyToPostArgs{PostID: "abc123", Content: "hi"})
		return err
	}},
	{"delete_post", func(h *handlers) error {
		_, _, err := h.deletePost(context.Background(), nil, DeletePostArgs{ThingID: "abc123"})
		return err
	}},
	{"delete_comment", func(h *handlers) error {
		_, _, err := h.deleteComment(context.Background(), nil, DeleteCommentArgs{ThingID: "abc123"})
		return err
	}},
	{"edit_post", func(h *handlers) error {
		_, _, err := h.editPost(context.Background(), nil, EditPostArgs{ThingID: "abc123", NewText: "x"})
		return err
	}},
	{"edit_comment", func(h *handlers) error {
		_, _, err := h.editComment(context.Background(), nil, EditCommentArgs{ThingID: "abc123", NewText: "x"})
		return err
	}},
}

func TestWriteGateWithoutCredentials(t *testing.T) {
	for _, tt := range writeToolCalls {
		t.Run(tt.name, func(t *testing.T) {
			h := &handlers{cfg: &config.Config{WriteCredsConfigured: false}, client: nil}
			err := tt.call(h)
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if err.Error() != ErrUserAuthRequired {
				t.Errorf("got %q, want %q", err.Error(), ErrUserAuthRequired)
			}
		})
	}
}

func TestWriteToolsRequireClient(t *testing.T) {
	// With credentials configured but no client, every write tool (using a
	// bare thing id so the comment guards do not fire) reports the
	// uninitialized client.
	for _, tt := range writeToolCalls {
		t.Run(tt.name, func(t *testing.T) {
			h := &handlers{cfg: &config.Config{WriteCredsConfigured: true}, client: nil}
			err := tt.call(h)
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if err.Error() != "Reddit client not initialized" {
				t.Errorf("got %q, want %q", err.Error(), "Reddit client not initialized")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Read tools without a client → "Reddit client not initialized".
// ---------------------------------------------------------------------------

func TestReadToolsRequireClient(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		call func(h *handlers) error
	}{
		{"get_user_info", func(h *handlers) error {
			_, _, err := h.getUserInfo(ctx, nil, GetUserInfoArgs{Username: "spez"})
			return err
		}},
		{"get_user_posts", func(h *handlers) error {
			_, _, err := h.getUserPosts(ctx, nil, GetUserPostsArgs{Username: "spez", Sort: "new", TimeFilter: "all", Limit: 10})
			return err
		}},
		{"get_user_comments", func(h *handlers) error {
			_, _, err := h.getUserComments(ctx, nil, GetUserCommentsArgs{Username: "spez", Sort: "new", TimeFilter: "all", Limit: 10})
			return err
		}},
		{"get_reddit_post", func(h *handlers) error {
			_, _, err := h.getRedditPost(ctx, nil, GetRedditPostArgs{Subreddit: "golang", PostID: "abc123"})
			return err
		}},
		{"get_top_posts", func(h *handlers) error {
			_, _, err := h.getTopPosts(ctx, nil, GetTopPostsArgs{TimeFilter: "week", Limit: 10})
			return err
		}},
		{"browse_subreddit", func(h *handlers) error {
			_, _, err := h.browseSubreddit(ctx, nil, BrowseSubredditArgs{Sort: "hot", TimeFilter: "week", Limit: 10})
			return err
		}},
		{"get_subreddit_info", func(h *handlers) error {
			_, _, err := h.getSubredditInfo(ctx, nil, GetSubredditInfoArgs{SubredditName: "golang"})
			return err
		}},
		{"get_trending_subreddits", func(h *handlers) error {
			_, _, err := h.getTrendingSubreddits(ctx, nil, GetTrendingSubredditsArgs{})
			return err
		}},
		{"search_reddit", func(h *handlers) error {
			_, _, err := h.searchReddit(ctx, nil, SearchRedditArgs{Query: "golang", Sort: "relevance", TimeFilter: "all", Limit: 10, Type: "link"})
			return err
		}},
		{"get_post_comments", func(h *handlers) error {
			_, _, err := h.getPostComments(ctx, nil, GetPostCommentsArgs{PostID: "abc123", Subreddit: "golang", Sort: "best", Limit: 100})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &handlers{cfg: &config.Config{}, client: nil}
			err := tt.call(h)
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if err.Error() != "Reddit client not initialized" {
				t.Errorf("got %q, want %q", err.Error(), "Reddit client not initialized")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// search_reddit blank-query pre-check (.spec/tools.md §2.10).
// ---------------------------------------------------------------------------

func TestSearchRedditBlankQuery(t *testing.T) {
	tests := []struct {
		name  string
		query string
	}{
		{"empty", ""},
		{"spaces", "   "},
		{"tabs and newlines", "\t\n "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &handlers{cfg: &config.Config{}, client: nil}
			_, _, err := h.searchReddit(context.Background(), nil, SearchRedditArgs{Query: tt.query})
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if err.Error() != "Search query cannot be empty" {
				t.Errorf("got %q, want %q", err.Error(), "Search query cannot be empty")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// get_post_comments required-args pre-check (.spec/tools.md §2.17).
// ---------------------------------------------------------------------------

func TestGetPostCommentsRequiredArgs(t *testing.T) {
	tests := []struct {
		name      string
		postID    string
		subreddit string
	}{
		{"empty post_id", "", "golang"},
		{"empty subreddit", "abc123", ""},
		{"both empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &handlers{cfg: &config.Config{}, client: nil}
			_, _, err := h.getPostComments(context.Background(), nil, GetPostCommentsArgs{PostID: tt.postID, Subreddit: tt.subreddit})
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if err.Error() != "post_id and subreddit are required" {
				t.Errorf("got %q, want %q", err.Error(), "post_id and subreddit are required")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// decisions §3 thing-ID guard: comment ops reject t3_-prefixed input with a
// clear error (never a "t1_t3_…" double prefix).
// ---------------------------------------------------------------------------

func TestCommentToolsRejectPostThingID(t *testing.T) {
	const inner = `thing_id "t3_abc123" is a post ID (t3_ prefix); expected a comment ID (bare or t1_-prefixed)`
	tests := []struct {
		name string
		call func(h *handlers) error
		want string
	}{
		{"delete_comment", func(h *handlers) error {
			_, _, err := h.deleteComment(context.Background(), nil, DeleteCommentArgs{ThingID: "t3_abc123"})
			return err
		}, "Failed to delete comment: " + inner},
		{"edit_comment", func(h *handlers) error {
			_, _, err := h.editComment(context.Background(), nil, EditCommentArgs{ThingID: "t3_abc123", NewText: "x"})
			return err
		}, "Failed to edit comment: " + inner},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Client deliberately nil: the guard must fire BEFORE any client
			// interaction (and before the client-nil check).
			h := &handlers{cfg: &config.Config{WriteCredsConfigured: true}, client: nil}
			err := tt.call(h)
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if err.Error() != tt.want {
				t.Errorf("got %q, want %q", err.Error(), tt.want)
			}
		})
	}
}

func TestCommentToolsAcceptBareAndT1IDs(t *testing.T) {
	// Bare and t1_-prefixed ids pass the guard and reach the client-nil
	// check, proving the guard only fires on t3_.
	for _, id := range []string{"abc123", "t1_abc123"} {
		t.Run(id, func(t *testing.T) {
			h := &handlers{cfg: &config.Config{WriteCredsConfigured: true}, client: nil}
			_, _, err := h.deleteComment(context.Background(), nil, DeleteCommentArgs{ThingID: id})
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if err.Error() != "Reddit client not initialized" {
				t.Errorf("got %q, want %q", err.Error(), "Reddit client not initialized")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Pure rendering helpers.
// ---------------------------------------------------------------------------

func TestCommentIndent(t *testing.T) {
	tests := []struct {
		depth int
		want  string
	}{
		{-1, ""},
		{0, ""},
		{1, "└─"},
		{2, "└─└─"},
		{3, "└─└─└─"},
		{4, "└─└─└─"}, // capped at 3
		{10, "└─└─└─"},
	}
	for _, tt := range tests {
		if got := commentIndent(tt.depth); got != tt.want {
			t.Errorf("commentIndent(%d) = %q, want %q", tt.depth, got, tt.want)
		}
	}
}

func TestListPostFlags(t *testing.T) {
	tests := []struct {
		name    string
		over18  bool
		spoiler bool
		want    string
	}{
		{"none", false, false, ""},
		{"nsfw only", true, false, "**NSFW**"},
		{"spoiler only", false, true, "**Spoiler**"},
		{"both in order", true, true, "**NSFW** **Spoiler**"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(listPostFlags(reddit.Post{Over18: tt.over18, Spoiler: tt.spoiler}), " ")
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestUserCommentFlags(t *testing.T) {
	tests := []struct {
		name        string
		edited      bool
		isSubmitter bool
		want        string
	}{
		{"none", false, false, ""},
		{"edited only", true, false, "*(edited)*"},
		{"op only", false, true, "**OP**"},
		{"both in order", true, true, "*(edited)* **OP**"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(userCommentFlags(reddit.Comment{Edited: tt.edited, IsSubmitter: tt.isSubmitter}), " ")
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTitleWithFlags(t *testing.T) {
	tests := []struct {
		name  string
		index int
		title string
		flags []string
		want  string
	}{
		// Heading keeps the trailing space when there are no flags
		// (.spec/formatters.md §3.3).
		{"no flags trailing space", 0, "Hello World", nil, "### 1. Hello World "},
		{"one flag", 1, "Spicy", []string{"**NSFW**"}, "### 2. Spicy **NSFW**"},
		{"two flags", 9, "Both", []string{"**NSFW**", "**Spoiler**"}, "### 10. Both **NSFW** **Spoiler**"},
		{"comment heading", 0, "Comment", []string{"*(edited)*", "**OP**"}, "### 1. Comment *(edited)* **OP**"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := titleWithFlags(tt.index, tt.title, tt.flags); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFeedLocationAndHeading(t *testing.T) {
	// decisions §8: empty subreddit = home feed everywhere.
	tests := []struct {
		subreddit   string
		wantLoc     string
		wantHeading string
	}{
		{"", "home feed", "Home Feed"},
		{"golang", "r/golang", "r/golang"},
	}
	for _, tt := range tests {
		if got := feedLocation(tt.subreddit); got != tt.wantLoc {
			t.Errorf("feedLocation(%q) = %q, want %q", tt.subreddit, got, tt.wantLoc)
		}
		if got := feedHeading(tt.subreddit); got != tt.wantHeading {
			t.Errorf("feedHeading(%q) = %q, want %q", tt.subreddit, got, tt.wantHeading)
		}
	}
}

func TestBrowseTimeSuffix(t *testing.T) {
	tests := []struct {
		sort string
		want string
	}{
		{"hot", ""},
		{"new", ""},
		{"rising", ""},
		{"top", ", week"},
		{"controversial", ", week"},
	}
	for _, tt := range tests {
		if got := browseTimeSuffix(tt.sort, "week"); got != tt.want {
			t.Errorf("browseTimeSuffix(%q, \"week\") = %q, want %q", tt.sort, got, tt.want)
		}
	}
}

func TestJoinedFlags(t *testing.T) {
	tests := []struct {
		name  string
		flags []string
		want  string
	}{
		{"empty renders None", nil, "None"},
		{"single", []string{"NSFW"}, "NSFW"},
		{"joined comma-space", []string{"NSFW", "Spoiler", "Edited"}, "NSFW, Spoiler, Edited"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := joinedFlags(tt.flags); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBulletSectionOmitsDanglingBullet(t *testing.T) {
	// decisions §12: empty analysis omits the "- " line entirely (no
	// dangling bullet). The non-empty path goes through
	// format.RenderBulletList and is covered once internal/format lands.
	if got := bulletSection("Engagement Analysis", nil); got != "## Engagement Analysis" {
		t.Errorf("got %q, want %q", got, "## Engagement Analysis")
	}
}

func TestCommentThingIDError(t *testing.T) {
	got := commentThingIDError("t3_xyz").Error()
	want := `thing_id "t3_xyz" is a post ID (t3_ prefix); expected a comment ID (bare or t1_-prefixed)`
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// ---------------------------------------------------------------------------
// Bearer gate (decisions §21, §24 added coverage).
// ---------------------------------------------------------------------------

func TestBearerTokenMiddleware(t *testing.T) {
	const token = "super-secret-token"
	tests := []struct {
		name       string
		authHeader string
		setHeader  bool
		wantStatus int
		wantBody   string // "" means the protected handler ran
	}{
		{"no header", "", false, http.StatusUnauthorized, "Missing or invalid Authorization header"},
		{"empty header", "", true, http.StatusUnauthorized, "Missing or invalid Authorization header"},
		{"wrong scheme", "Basic abc", true, http.StatusUnauthorized, "Missing or invalid Authorization header"},
		{"lowercase bearer", "bearer " + token, true, http.StatusUnauthorized, "Missing or invalid Authorization header"},
		{"bearer no space", "Bearer" + token, true, http.StatusUnauthorized, "Missing or invalid Authorization header"},
		{"wrong token", "Bearer nope", true, http.StatusForbidden, "Invalid token"},
		{"token with trailing space", "Bearer " + token + " ", true, http.StatusForbidden, "Invalid token"},
		{"valid token", "Bearer " + token, true, http.StatusOK, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusOK)
			})
			mw := BearerTokenMiddleware(token)(next)

			req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			if tt.setHeader {
				req.Header.Set("Authorization", tt.authHeader)
			}
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.wantBody == "" {
				if !called {
					t.Error("protected handler was not called")
				}
			} else {
				if called {
					t.Error("protected handler ran despite auth failure")
				}
				if got := strings.TrimSpace(rec.Body.String()); got != tt.wantBody {
					t.Errorf("body = %q, want %q", got, tt.wantBody)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// search_reddit type=sr/user rendering (decisions §4 fix): t5/t2 results from
// reddit.Client.SearchReddit's documented Post mapping render subreddit/user
// markdown blocks instead of the t3 post template.
// ---------------------------------------------------------------------------

func TestSubredditSearchBlock(t *testing.T) {
	// Post fields per the client's t5 mapping: Subreddit=display_name,
	// Title=title, Score=subscribers, Selftext=public_description, URL=link.
	p := reddit.Post{
		ID:        "2rc7j",
		Title:     "The Go Programming Language",
		Subreddit: "golang",
		Selftext:  "Gophers unite",
		Score:     250000,
		URL:       "https://reddit.com/r/golang/",
		Permalink: "/r/golang/",
	}
	want := `### 1. r/golang
- Title: The Go Programming Language
- Subscribers: 250,000
- Description: Gophers unite
- Link: https://reddit.com/r/golang/`
	if got := subredditSearchBlock(0, p); got != want {
		t.Errorf("subredditSearchBlock = %q, want %q", got, want)
	}

	t.Run("NSFW flag", func(t *testing.T) {
		p := reddit.Post{Subreddit: "spicy", Over18: true, URL: "https://reddit.com/r/spicy/"}
		got := subredditSearchBlock(1, p)
		if !strings.HasPrefix(got, "### 2. r/spicy **NSFW**\n") {
			t.Errorf("heading = %q, want NSFW flag", strings.SplitN(got, "\n", 2)[0])
		}
	})
}

func TestUserSearchBlock(t *testing.T) {
	// Post fields per the client's t2 mapping: Author=name, Score=karma,
	// URL=profile link.
	p := reddit.Post{
		ID:     "u9x",
		Title:  "gopher",
		Author: "gopher",
		Score:  9000,
		URL:    "https://reddit.com/user/gopher",
	}
	want := `### 1. u/gopher
- Karma: 9,000
- Link: https://reddit.com/user/gopher`
	if got := userSearchBlock(0, p); got != want {
		t.Errorf("userSearchBlock = %q, want %q", got, want)
	}
}

// searchResultBlock dispatches by the child's ACTUAL kind (Post.Kind from
// reddit.Client.SearchReddit), not the requested search type, so mixed-kind
// listings render sensibly (decisions §4). An empty Kind falls back to the
// requested type (pre-discriminator behavior).
func TestSearchResultBlockDispatch(t *testing.T) {
	t3 := reddit.Post{Kind: "t3", Title: "A post", Subreddit: "golang", Author: "alice", Permalink: "/r/golang/comments/p1/x/"}
	t5 := reddit.Post{Kind: "t5", Subreddit: "golang", Title: "Go", URL: "https://reddit.com/r/golang/"}
	t2 := reddit.Post{Kind: "t2", Author: "gopher", URL: "https://reddit.com/user/gopher"}

	tests := []struct {
		name          string
		post          reddit.Post
		requestedType string
		wantHeading   string
	}{
		// Per-kind dispatch regardless of the requested type.
		{"t3 in type=link", t3, "link", "### 1. A post "},
		{"t3 in type=sr (mixed listing)", t3, "sr", "### 1. A post "},
		{"t5 in type=sr", t5, "sr", "### 1. r/golang"},
		{"t5 in type=link (mixed listing)", t5, "link", "### 1. r/golang"},
		{"t2 in type=user", t2, "user", "### 1. u/gopher"},
		{"t2 in type=link (mixed listing)", t2, "link", "### 1. u/gopher"},
		// Zero-value Kind → requested type decides (fallback).
		{"no kind, type=link", reddit.Post{Title: "A post"}, "link", "### 1. A post "},
		{"no kind, type=sr", reddit.Post{Subreddit: "golang"}, "sr", "### 1. r/golang"},
		{"no kind, type=user", reddit.Post{Author: "gopher"}, "user", "### 1. u/gopher"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := searchResultBlock(0, tt.post, tt.requestedType)
			heading := strings.SplitN(got, "\n", 2)[0]
			if heading != tt.wantHeading {
				t.Errorf("heading = %q, want %q", heading, tt.wantHeading)
			}
		})
	}

	t.Run("t3 renders the verbatim post template", func(t *testing.T) {
		p := reddit.Post{
			Kind: "t3", Title: "A post", Subreddit: "golang", Author: "alice",
			Score: 1234, UpvoteRatio: 0.97, NumComments: 56, CreatedUTC: 0,
			Permalink: "/r/golang/comments/p1/x/",
		}
		// The trailing space after a flagless title is a deliberate
		// heading-template quirk (kept; decisions §12).
		want := "### 1. A post \n" + `- Subreddit: r/golang
- Author: u/alice
- Score: 1,234 (97.0% upvoted)
- Comments: 56
- Posted: 1/1/1970, 12:00:00 AM
- Link: https://reddit.com/r/golang/comments/p1/x/`
		if got := searchResultBlock(0, p, "link"); got != want {
			t.Errorf("linkSearchBlock = %q, want %q", got, want)
		}
	})
}
