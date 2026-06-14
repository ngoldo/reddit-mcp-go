package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ngoldo/reddit-mcp-go/internal/format"
	"github.com/ngoldo/reddit-mcp-go/internal/reddit"
)

// ---------------------------------------------------------------------------
// Schema-building helpers. Property descriptions, enums, defaults and bounds
// below are VERBATIM from .spec/tools.md §2 — do not edit casually.
// ---------------------------------------------------------------------------

func fptr(v float64) *float64 { return &v }

func stringProp(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: desc}
}

func enumProp(desc, def string, values ...string) *jsonschema.Schema {
	enum := make([]any, len(values))
	for i, v := range values {
		enum[i] = v
	}
	return &jsonschema.Schema{
		Type:        "string",
		Description: desc,
		Enum:        enum,
		Default:     json.RawMessage(strconv.Quote(def)),
	}
}

// numberProp builds a bounded number property with a default:
// JSON type "number" (NOT "integer" — decision §3 in the package comment).
func numberProp(desc string, min, max, def float64) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "number",
		Description: desc,
		Minimum:     fptr(min),
		Maximum:     fptr(max),
		Default:     json.RawMessage(strconv.FormatFloat(def, 'f', -1, 64)),
	}
}

func boolProp(desc string, def bool) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "boolean",
		Description: desc,
		Default:     json.RawMessage(strconv.FormatBool(def)),
	}
}

func objectSchema(required []string, props map[string]*jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: props, Required: required}
}

// emptySchema is the empty object schema for parameterless tools.
func emptySchema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{}}
}

// Shared enum value sets.
var (
	timeFilterValues  = []string{"hour", "day", "week", "month", "year", "all"}
	userSortValues    = []string{"new", "hot", "top"}
	browseSortValues  = []string{"hot", "new", "top", "rising", "controversial"}
	searchSortValues  = []string{"relevance", "hot", "top", "new", "comments"}
	searchTypeValues  = []string{"link", "sr", "user"}
	commentSortValues = []string{"best", "top", "new", "controversial", "old", "qa"}
)

// ---------------------------------------------------------------------------
// Tool input structs. json tags are the wire names; jsonschema tags duplicate
// the verbatim descriptions as documentation (the explicit InputSchema is
// authoritative — package-comment decision §1). Optional params carry
// omitempty; numeric params are float64 (decision §3).
// ---------------------------------------------------------------------------

// TestConnectionArgs — test_connection takes no parameters.
type TestConnectionArgs struct{}

// GetUserInfoArgs — get_user_info.
type GetUserInfoArgs struct {
	Username string `json:"username" jsonschema:"The Reddit username (without u/ prefix)"`
}

// GetUserPostsArgs — get_user_posts.
type GetUserPostsArgs struct {
	Username   string  `json:"username" jsonschema:"The Reddit username (without u/ prefix)"`
	Sort       string  `json:"sort,omitempty" jsonschema:"Sort order for posts"`
	TimeFilter string  `json:"time_filter,omitempty" jsonschema:"Time filter for top posts"`
	Limit      float64 `json:"limit,omitempty" jsonschema:"Number of posts to retrieve"`
}

// GetUserCommentsArgs — get_user_comments.
type GetUserCommentsArgs struct {
	Username   string  `json:"username" jsonschema:"The Reddit username (without u/ prefix)"`
	Sort       string  `json:"sort,omitempty" jsonschema:"Sort order for comments"`
	TimeFilter string  `json:"time_filter,omitempty" jsonschema:"Time filter for top comments"`
	Limit      float64 `json:"limit,omitempty" jsonschema:"Number of comments to retrieve"`
}

// GetRedditPostArgs — get_reddit_post.
type GetRedditPostArgs struct {
	Subreddit string `json:"subreddit" jsonschema:"The subreddit name (without r/ prefix)"`
	PostID    string `json:"post_id" jsonschema:"The Reddit post ID"`
}

// GetTopPostsArgs — get_top_posts.
type GetTopPostsArgs struct {
	Subreddit  string  `json:"subreddit,omitempty" jsonschema:"The subreddit name (without r/ prefix). Leave empty for home feed"`
	TimeFilter string  `json:"time_filter,omitempty" jsonschema:"Time period for top posts"`
	Limit      float64 `json:"limit,omitempty" jsonschema:"Number of posts to retrieve"`
}

// BrowseSubredditArgs — browse_subreddit.
type BrowseSubredditArgs struct {
	Subreddit  string  `json:"subreddit,omitempty" jsonschema:"The subreddit name (without r/ prefix). Leave empty for home feed"`
	Sort       string  `json:"sort,omitempty" jsonschema:"Sort order for posts"`
	TimeFilter string  `json:"time_filter,omitempty" jsonschema:"Time period (only applies to top and controversial sorts)"`
	Limit      float64 `json:"limit,omitempty" jsonschema:"Number of posts to retrieve"`
}

// GetSubredditInfoArgs — get_subreddit_info.
type GetSubredditInfoArgs struct {
	SubredditName string `json:"subreddit_name" jsonschema:"The subreddit name (without r/ prefix)"`
}

// GetTrendingSubredditsArgs — get_trending_subreddits takes no parameters.
type GetTrendingSubredditsArgs struct{}

// SearchRedditArgs — search_reddit.
type SearchRedditArgs struct {
	Query      string  `json:"query" jsonschema:"Search query"`
	Subreddit  string  `json:"subreddit,omitempty" jsonschema:"Limit search to specific subreddit (without r/ prefix)"`
	Sort       string  `json:"sort,omitempty" jsonschema:"Sort order"`
	TimeFilter string  `json:"time_filter,omitempty" jsonschema:"Time filter"`
	Limit      float64 `json:"limit,omitempty" jsonschema:"Number of results"`
	Type       string  `json:"type,omitempty" jsonschema:"Type of content to search"`
}

// CreatePostArgs — create_post.
type CreatePostArgs struct {
	Subreddit string `json:"subreddit" jsonschema:"The subreddit name (without r/ prefix)"`
	Title     string `json:"title" jsonschema:"The post title"`
	Content   string `json:"content" jsonschema:"The post content (text for self posts, URL for link posts)"`
	IsSelf    bool   `json:"is_self,omitempty" jsonschema:"Whether this is a self post (text) or link post"`
}

// ReplyToPostArgs — reply_to_post.
type ReplyToPostArgs struct {
	PostID  string `json:"post_id" jsonschema:"The Reddit post ID (thing_id, e.g., t3_xxxxx for posts, t1_xxxxx for comments)"`
	Content string `json:"content" jsonschema:"The reply content"`
}

// DeletePostArgs — delete_post.
type DeletePostArgs struct {
	ThingID string `json:"thing_id" jsonschema:"The full Reddit thing ID (e.g., 't3_abc123' for posts) or just the post ID (e.g., 'abc123'). The 't3_' prefix will be added automatically if missing."`
}

// DeleteCommentArgs — delete_comment.
type DeleteCommentArgs struct {
	ThingID string `json:"thing_id" jsonschema:"The full Reddit thing ID (e.g., 't1_abc123' for comments) or just the comment ID (e.g., 'abc123'). The 't1_' prefix will be added automatically if missing."`
}

// EditPostArgs — edit_post.
type EditPostArgs struct {
	ThingID string `json:"thing_id" jsonschema:"The full Reddit thing ID (e.g., 't3_abc123' for posts) or just the post ID (e.g., 'abc123'). The 't3_' prefix will be added automatically if missing."`
	NewText string `json:"new_text" jsonschema:"The new text content for the post. Supports Reddit markdown formatting."`
}

// EditCommentArgs — edit_comment.
type EditCommentArgs struct {
	ThingID string `json:"thing_id" jsonschema:"The full Reddit thing ID (e.g., 't1_abc123' for comments) or just the comment ID (e.g., 'abc123'). The 't1_' prefix will be added automatically if missing."`
	NewText string `json:"new_text" jsonschema:"The new text content for the comment. Supports Reddit markdown formatting."`
}

// GetPostCommentsArgs — get_post_comments.
type GetPostCommentsArgs struct {
	PostID    string  `json:"post_id" jsonschema:"The Reddit post ID"`
	Subreddit string  `json:"subreddit" jsonschema:"The subreddit name (without r/ prefix)"`
	Sort      string  `json:"sort,omitempty" jsonschema:"Comment sort order"`
	Limit     float64 `json:"limit,omitempty" jsonschema:"Maximum number of comments to retrieve"`
}

// ---------------------------------------------------------------------------
// Registration — order per .spec/tools.md §2.
// ---------------------------------------------------------------------------

func registerTools(srv *mcp.Server, h *handlers) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "test_connection",
		Description: "Test the Reddit MCP Server connection and configuration",
		InputSchema: emptySchema(),
	}, h.testConnection)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_user_info",
		Description: "Get detailed information about a Reddit user including karma, account status, and activity analysis",
		InputSchema: objectSchema([]string{"username"}, map[string]*jsonschema.Schema{
			"username": stringProp("The Reddit username (without u/ prefix)"),
		}),
	}, h.getUserInfo)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_user_posts",
		Description: "Get recent posts by a Reddit user with sorting and filtering options",
		InputSchema: objectSchema([]string{"username"}, map[string]*jsonschema.Schema{
			"username":    stringProp("The Reddit username (without u/ prefix)"),
			"sort":        enumProp("Sort order for posts", "new", userSortValues...),
			"time_filter": enumProp("Time filter for top posts", "all", timeFilterValues...),
			"limit":       numberProp("Number of posts to retrieve", 1, 100, 10),
		}),
	}, h.getUserPosts)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_user_comments",
		Description: "Get recent comments by a Reddit user with sorting and filtering options",
		InputSchema: objectSchema([]string{"username"}, map[string]*jsonschema.Schema{
			"username":    stringProp("The Reddit username (without u/ prefix)"),
			"sort":        enumProp("Sort order for comments", "new", userSortValues...),
			"time_filter": enumProp("Time filter for top comments", "all", timeFilterValues...),
			"limit":       numberProp("Number of comments to retrieve", 1, 100, 10),
		}),
	}, h.getUserComments)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_reddit_post",
		Description: "Get detailed information about a specific Reddit post including content, stats, and engagement analysis",
		InputSchema: objectSchema([]string{"subreddit", "post_id"}, map[string]*jsonschema.Schema{
			"subreddit": stringProp("The subreddit name (without r/ prefix)"),
			"post_id":   stringProp("The Reddit post ID"),
		}),
	}, h.getRedditPost)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_top_posts",
		Description: "Get top posts from a subreddit or from the Reddit home feed",
		InputSchema: objectSchema(nil, map[string]*jsonschema.Schema{
			"subreddit":   stringProp("The subreddit name (without r/ prefix). Leave empty for home feed"),
			"time_filter": enumProp("Time period for top posts", "week", timeFilterValues...),
			"limit":       numberProp("Number of posts to retrieve", 1, 100, 10),
		}),
	}, h.getTopPosts)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "browse_subreddit",
		Description: "Browse posts from a subreddit or the Reddit home feed with a sort order (hot, new, top, rising, controversial). The time_filter only applies to top and controversial sorts.",
		InputSchema: objectSchema(nil, map[string]*jsonschema.Schema{
			"subreddit":   stringProp("The subreddit name (without r/ prefix). Leave empty for home feed"),
			"sort":        enumProp("Sort order for posts", "hot", browseSortValues...),
			"time_filter": enumProp("Time period (only applies to top and controversial sorts)", "week", timeFilterValues...),
			"limit":       numberProp("Number of posts to retrieve", 1, 100, 10),
		}),
	}, h.browseSubreddit)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_subreddit_info",
		Description: "Get detailed information about a subreddit including description, stats, and community analysis",
		InputSchema: objectSchema([]string{"subreddit_name"}, map[string]*jsonschema.Schema{
			"subreddit_name": stringProp("The subreddit name (without r/ prefix)"),
		}),
	}, h.getSubredditInfo)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_trending_subreddits",
		Description: "Get a list of currently trending subreddits",
		InputSchema: emptySchema(),
	}, h.getTrendingSubreddits)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "search_reddit",
		Description: "Search Reddit for posts and content across subreddits",
		InputSchema: objectSchema([]string{"query"}, map[string]*jsonschema.Schema{
			"query":       stringProp("Search query"),
			"subreddit":   stringProp("Limit search to specific subreddit (without r/ prefix)"),
			"sort":        enumProp("Sort order", "relevance", searchSortValues...),
			"time_filter": enumProp("Time filter", "all", timeFilterValues...),
			"limit":       numberProp("Number of results", 1, 100, 10),
			"type":        enumProp("Type of content to search", "link", searchTypeValues...),
		}),
	}, h.searchReddit)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "create_post",
		Description: "Create a new post in a subreddit (requires REDDIT_USERNAME and REDDIT_PASSWORD). WARNING: Rapid posting or duplicate content may trigger Reddit's spam detection and result in account bans. Consider enabling REDDIT_SAFE_MODE=standard for protection.",
		InputSchema: objectSchema([]string{"subreddit", "title", "content"}, map[string]*jsonschema.Schema{
			"subreddit": stringProp("The subreddit name (without r/ prefix)"),
			"title":     stringProp("The post title"),
			"content":   stringProp("The post content (text for self posts, URL for link posts)"),
			"is_self":   boolProp("Whether this is a self post (text) or link post", true),
		}),
	}, h.createPost)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "reply_to_post",
		Description: "Post a reply to an existing Reddit post or comment (requires REDDIT_USERNAME and REDDIT_PASSWORD). WARNING: Rapid commenting or duplicate content may trigger Reddit's spam detection. Enable REDDIT_SAFE_MODE=standard for rate limiting and duplicate detection.",
		InputSchema: objectSchema([]string{"post_id", "content"}, map[string]*jsonschema.Schema{
			"post_id": stringProp("The Reddit post ID (thing_id, e.g., t3_xxxxx for posts, t1_xxxxx for comments)"),
			"content": stringProp("The reply content"),
		}),
	}, h.replyToPost)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "delete_post",
		Description: "Delete your own Reddit post (requires REDDIT_USERNAME and REDDIT_PASSWORD). WARNING: This action is permanent and cannot be undone!",
		InputSchema: objectSchema([]string{"thing_id"}, map[string]*jsonschema.Schema{
			"thing_id": stringProp("The full Reddit thing ID (e.g., 't3_abc123' for posts) or just the post ID (e.g., 'abc123'). The 't3_' prefix will be added automatically if missing."),
		}),
	}, h.deletePost)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "delete_comment",
		Description: "Delete your own Reddit comment (requires REDDIT_USERNAME and REDDIT_PASSWORD). WARNING: This action is permanent and cannot be undone!",
		InputSchema: objectSchema([]string{"thing_id"}, map[string]*jsonschema.Schema{
			"thing_id": stringProp("The full Reddit thing ID (e.g., 't1_abc123' for comments) or just the comment ID (e.g., 'abc123'). The 't1_' prefix will be added automatically if missing."),
		}),
	}, h.deleteComment)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "edit_post",
		Description: "Edit your own Reddit post (self-text posts only, requires REDDIT_USERNAME and REDDIT_PASSWORD). You can only edit the text content of self posts, not titles or link posts. WARNING: Rapid edits may trigger spam detection. Enable REDDIT_SAFE_MODE for protection.",
		InputSchema: objectSchema([]string{"thing_id", "new_text"}, map[string]*jsonschema.Schema{
			"thing_id": stringProp("The full Reddit thing ID (e.g., 't3_abc123' for posts) or just the post ID (e.g., 'abc123'). The 't3_' prefix will be added automatically if missing."),
			"new_text": stringProp("The new text content for the post. Supports Reddit markdown formatting."),
		}),
	}, h.editPost)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "edit_comment",
		Description: "Edit your own Reddit comment (requires REDDIT_USERNAME and REDDIT_PASSWORD). Update the text content of a comment you previously posted. WARNING: Rapid edits may trigger spam detection. Enable REDDIT_SAFE_MODE for protection.",
		InputSchema: objectSchema([]string{"thing_id", "new_text"}, map[string]*jsonschema.Schema{
			"thing_id": stringProp("The full Reddit thing ID (e.g., 't1_abc123' for comments) or just the comment ID (e.g., 'abc123'). The 't1_' prefix will be added automatically if missing."),
			"new_text": stringProp("The new text content for the comment. Supports Reddit markdown formatting."),
		}),
	}, h.editComment)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_post_comments",
		Description: "Get comments from a specific Reddit post",
		InputSchema: objectSchema([]string{"post_id", "subreddit"}, map[string]*jsonschema.Schema{
			"post_id":   stringProp("The Reddit post ID"),
			"subreddit": stringProp("The subreddit name (without r/ prefix)"),
			"sort":      enumProp("Comment sort order", "best", commentSortValues...),
			"limit":     numberProp("Maximum number of comments to retrieve", 1, 500, 100),
		}),
	}, h.getPostComments)
}

// ---------------------------------------------------------------------------
// Handlers. Each doc comment references the authoritative spec section for
// the handler logic and the verbatim output template. Pre-checks (write gate,
// argument validation, thing-ID guards) run BEFORE the client-nil check so
// they fire even without an initialized client.
// ---------------------------------------------------------------------------

// testConnection — .spec/tools.md §2.1. Never fails, no network. Reports
// client initialized (h.client != nil), write access
// (h.cfg.WriteCredsConfigured), and h.cfg.Version.
func (h *handlers) testConnection(_ context.Context, _ *mcp.CallToolRequest, _ TestConnectionArgs) (*mcp.CallToolResult, any, error) {
	clientMark, clientState := "✗", "Not initialized"
	if h.client != nil {
		clientMark, clientState = "✓", "Initialized"
	}
	writeMark, writeState := "✗", "Read-only mode"
	if h.cfg.WriteCredsConfigured {
		writeMark, writeState = "✓", "Available"
	}
	return textResult(fmt.Sprintf(`Reddit MCP Server Status:
- Server: ✓ Running
- Reddit Client: %s %s
- Write Access: %s %s
- Version: %s

Ready to handle Reddit API requests!`,
		clientMark, clientState, writeMark, writeState, h.cfg.Version))
}

// getUserInfo — .spec/tools.md §2.2: client.GetUser, then format.FormatUserInfo
// rendered through the verbatim template. Error wrap: "Failed to get user info: {msg}".
func (h *handlers) getUserInfo(ctx context.Context, _ *mcp.CallToolRequest, args GetUserInfoArgs) (*mcp.CallToolResult, any, error) {
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	user, err := h.client.GetUser(ctx, args.Username)
	if err != nil {
		return toolErr("Failed to get user info", err)
	}
	info := format.FormatUserInfo(user)
	return textResult(fmt.Sprintf(`# User Information: u/%s

## Profile Overview
- Username: u/%s
- Karma:
  - Comment Karma: %s
  - Post Karma: %s
  - Total Karma: %s
- Account Status: %s
- Account Created: %s
- Profile URL: %s

## Activity Analysis
%s

## Recommendations
%s`,
		info.Username, info.Username,
		format.FormatNumber(info.CommentKarma), format.FormatNumber(info.PostKarma),
		format.FormatNumber(info.TotalKarma),
		strings.Join(info.AccountStatus, ", "), info.AccountCreated, info.ProfileURL,
		format.RenderBulletList(info.ActivityAnalysis),
		format.RenderBulletList(info.Recommendations)))
}

// getUserPosts — .spec/tools.md §2.3: client.GetUserPosts (raw fields, NOT
// FormatPostInfo; Posted uses format.FormatLocaleDateTime). Error wrap:
// "Failed to get user posts: {msg}". Empty → "No posts found for u/{username} with the specified filters."
func (h *handlers) getUserPosts(ctx context.Context, _ *mcp.CallToolRequest, args GetUserPostsArgs) (*mcp.CallToolResult, any, error) {
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	posts, err := h.client.GetUserPosts(ctx, args.Username, reddit.UserPostsOptions{
		Sort:       args.Sort,
		TimeFilter: args.TimeFilter,
		Limit:      int(args.Limit),
	})
	if err != nil {
		return toolErr("Failed to get user posts", err)
	}
	if len(posts) == 0 {
		return textResult(fmt.Sprintf("No posts found for u/%s with the specified filters.", args.Username))
	}
	blocks := make([]string, len(posts))
	for i, p := range posts {
		blocks[i] = fmt.Sprintf(`%s
- Subreddit: r/%s
- Score: %s (%s%% upvoted)
- Comments: %s
- Posted: %s
- Link: https://reddit.com%s`,
			titleWithFlags(i, p.Title, listPostFlags(p)),
			p.Subreddit, format.FormatNumber(p.Score), format.FormatPercent(p.UpvoteRatio),
			format.FormatNumber(p.NumComments), format.FormatLocaleDateTime(p.CreatedUTC), p.Permalink)
	}
	return textResult(fmt.Sprintf("# Posts by u/%s (%s - %s)\n\n%s",
		args.Username, args.Sort, args.TimeFilter, strings.Join(blocks, "\n\n")))
}

// getUserComments — .spec/tools.md §2.4: client.GetUserComments; body uses the
// 300+"..." tool-layer truncation (format.TruncateCommentBody) and only the
// first body line lands inside the "> " blockquote. Error wrap:
// "Failed to get user comments: {msg}".
func (h *handlers) getUserComments(ctx context.Context, _ *mcp.CallToolRequest, args GetUserCommentsArgs) (*mcp.CallToolResult, any, error) {
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	comments, err := h.client.GetUserComments(ctx, args.Username, reddit.UserCommentsOptions{
		Sort:       args.Sort,
		TimeFilter: args.TimeFilter,
		Limit:      int(args.Limit),
	})
	if err != nil {
		return toolErr("Failed to get user comments", err)
	}
	if len(comments) == 0 {
		return textResult(fmt.Sprintf("No comments found for u/%s with the specified filters.", args.Username))
	}
	blocks := make([]string, len(comments))
	for i, c := range comments {
		blocks[i] = fmt.Sprintf(`%s
In r/%s on "%s"

> %s

- Score: %s
- Posted: %s
- Link: https://reddit.com%s`,
			titleWithFlags(i, "Comment", userCommentFlags(c)),
			c.Subreddit, c.SubmissionTitle,
			format.TruncateCommentBody(c.Body),
			format.FormatNumber(c.Score), format.FormatLocaleDateTime(c.CreatedUTC), c.Permalink)
	}
	return textResult(fmt.Sprintf("# Comments by u/%s (%s - %s)\n\n%s",
		args.Username, args.Sort, args.TimeFilter, strings.Join(blocks, "\n\n")))
}

// getRedditPost — .spec/tools.md §2.5: client.GetPost(post_id, subreddit)
// (note arg order), format.FormatPostInfo + verbatim template. A leading
// "t3_" on post_id is stripped (decisions §3). Error wrap:
// "Failed to get post: {msg}".
func (h *handlers) getRedditPost(ctx context.Context, _ *mcp.CallToolRequest, args GetRedditPostArgs) (*mcp.CallToolResult, any, error) {
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	post, err := h.client.GetPost(ctx, reddit.StripPostPrefix(args.PostID), args.Subreddit)
	if err != nil {
		return toolErr("Failed to get post", err)
	}
	info := format.FormatPostInfo(post)
	return textResult(fmt.Sprintf(`# Post from r/%s

## Post Details
- Title: %s
- Type: %s
- Author: u/%s

## Content
%s

## Stats
- Score: %s
- Upvote Ratio: %s%%
- Comments: %s

## Metadata
- Posted: %s
- Flags: %s
- Flair: %s

## Links
- Full Post: %s
- Short Link: %s

%s

## Best Time to Engage
%s`,
		args.Subreddit, info.Title, info.Type, info.Author, info.Content,
		format.FormatNumber(info.Stats.Score), format.FormatPercent(info.Stats.UpvoteRatio),
		format.FormatNumber(info.Stats.Comments),
		info.Metadata.Posted, joinedFlags(info.Metadata.Flags), info.Metadata.Flair,
		info.Links.FullPost, info.Links.ShortLink,
		bulletSection("Engagement Analysis", info.EngagementAnalysis),
		info.BestTimeToEngage))
}

// getTopPosts — .spec/tools.md §2.6: client.GetTopPosts(subreddit, time_filter,
// limit); per-post blocks via format.FormatPostInfo. Error wrap:
// "Failed to get top posts: {msg}". Empty subreddit = home feed (decisions §8).
func (h *handlers) getTopPosts(ctx context.Context, _ *mcp.CallToolRequest, args GetTopPostsArgs) (*mcp.CallToolResult, any, error) {
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	posts, err := h.client.GetTopPosts(ctx, args.Subreddit, args.TimeFilter, int(args.Limit))
	if err != nil {
		return toolErr("Failed to get top posts", err)
	}
	if len(posts) == 0 {
		return textResult(fmt.Sprintf("No posts found in %s for the specified time period.", feedLocation(args.Subreddit)))
	}
	blocks := make([]string, len(posts))
	for i, p := range posts {
		blocks[i] = formattedPostBlock(i, format.FormatPostInfo(p))
	}
	return textResult(fmt.Sprintf("# Top Posts from %s (%s)\n\n%s",
		feedHeading(args.Subreddit), args.TimeFilter, strings.Join(blocks, "\n\n")))
}

// browseSubreddit — .spec/tools.md §2.7: client.BrowseSubreddit; item template
// identical to get_top_posts; timeSuffix only for top/controversial. Error
// wrap: "Failed to browse subreddit: {msg}".
func (h *handlers) browseSubreddit(ctx context.Context, _ *mcp.CallToolRequest, args BrowseSubredditArgs) (*mcp.CallToolResult, any, error) {
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	posts, err := h.client.BrowseSubreddit(ctx, args.Subreddit, args.Sort, args.TimeFilter, int(args.Limit))
	if err != nil {
		return toolErr("Failed to browse subreddit", err)
	}
	if len(posts) == 0 {
		return textResult(fmt.Sprintf("No posts found in %s.", feedLocation(args.Subreddit)))
	}
	blocks := make([]string, len(posts))
	for i, p := range posts {
		blocks[i] = formattedPostBlock(i, format.FormatPostInfo(p))
	}
	return textResult(fmt.Sprintf("# %s posts from %s (%s%s)\n\n%s",
		args.Sort, feedHeading(args.Subreddit), args.Sort,
		browseTimeSuffix(args.Sort, args.TimeFilter), strings.Join(blocks, "\n\n")))
}

// getSubredditInfo — .spec/tools.md §2.8: client.GetSubredditInfo +
// format.FormatSubredditInfo + verbatim template. Error wrap:
// "Failed to get subreddit info: {msg}".
func (h *handlers) getSubredditInfo(ctx context.Context, _ *mcp.CallToolRequest, args GetSubredditInfoArgs) (*mcp.CallToolResult, any, error) {
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	sub, err := h.client.GetSubredditInfo(ctx, args.SubredditName)
	if err != nil {
		return toolErr("Failed to get subreddit info", err)
	}
	info := format.FormatSubredditInfo(sub)
	activeUsers := "Unknown"
	if info.Stats.ActiveUsers != nil {
		activeUsers = format.FormatNumber(*info.Stats.ActiveUsers)
	}
	return textResult(fmt.Sprintf(`# Subreddit Information: r/%s

## Overview
- Name: r/%s
- Title: %s
- Subscribers: %s
- Active Users: %s

## Description
%s

## Detailed Description
%s

## Metadata
- Created: %s
- Flags: %s

## Links
- Subreddit: %s
- Wiki: %s

%s

%s`,
		info.Name, info.Name, info.Title,
		format.FormatNumber(info.Stats.Subscribers), activeUsers,
		info.Description.Short, info.Description.Full,
		info.Metadata.Created, strings.Join(info.Metadata.Flags, ", "),
		info.Links.Subreddit, info.Links.Wiki,
		bulletSection("Community Analysis", info.CommunityAnalysis),
		bulletSection("Engagement Tips", info.EngagementTips)))
}

// getTrendingSubreddits — .spec/tools.md §2.9: client.GetTrendingSubreddits
// (ctx, 5); numbered "{i}. r/{name}" lines joined "\n". Error wrap:
// "Failed to get trending subreddits: {msg}". No empty-case branch: an empty
// list renders the header with nothing after it.
func (h *handlers) getTrendingSubreddits(ctx context.Context, _ *mcp.CallToolRequest, _ GetTrendingSubredditsArgs) (*mcp.CallToolResult, any, error) {
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	names, err := h.client.GetTrendingSubreddits(ctx, 5)
	if err != nil {
		return toolErr("Failed to get trending subreddits", err)
	}
	lines := make([]string, len(names))
	for i, name := range names {
		lines[i] = fmt.Sprintf("%d. r/%s", i+1, name)
	}
	return textResult("# Trending Subreddits\n\n" + strings.Join(lines, "\n"))
}

// searchReddit — .spec/tools.md §2.10: whitespace-only query → error
// "Search query cannot be empty" BEFORE calling the client; raw-field result
// blocks. Error wrap: "Failed to search: {msg}". decisions §4:
// reddit.Client.SearchReddit parses t5/t2 children into the documented Post
// mapping (with Post.Kind discriminating the result kind), and each result
// renders by its ACTUAL kind via searchResultBlock — t5 → subreddit block,
// t2 → user block (name, subscribers/karma, link), t3 → the verbatim post
// template — so even a mixed-kind listing renders sensibly; type=link
// renders the post template. The SDK applies the schema default, so args.Type
// is always one of link/sr/user (server.go design decision 2).
func (h *handlers) searchReddit(ctx context.Context, _ *mcp.CallToolRequest, args SearchRedditArgs) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(args.Query) == "" {
		return nil, nil, errors.New("Search query cannot be empty")
	}
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	posts, err := h.client.SearchReddit(ctx, args.Query, reddit.SearchOptions{
		Subreddit:  args.Subreddit,
		Sort:       args.Sort,
		TimeFilter: args.TimeFilter,
		Limit:      int(args.Limit),
		Type:       args.Type,
	})
	if err != nil {
		return toolErr("Failed to search", err)
	}
	searchLocation := ""
	if args.Subreddit != "" {
		searchLocation = " in r/" + args.Subreddit
	}
	if len(posts) == 0 {
		return textResult(fmt.Sprintf("No results found for \"%s\"%s.", args.Query, searchLocation))
	}
	blocks := make([]string, len(posts))
	for i, p := range posts {
		blocks[i] = searchResultBlock(i, p, args.Type)
	}
	return textResult(fmt.Sprintf("# Reddit Search Results for: \"%s\"%s\n\nSorted by: %s | Time: %s | Type: %s\n\n%s",
		args.Query, searchLocation, args.Sort, args.TimeFilter, args.Type, strings.Join(blocks, "\n\n")))
}

// createPost — .spec/tools.md §2.11: WRITE. Gate first: if
// !h.cfg.WriteCredsConfigured → error ErrUserAuthRequired. Then
// client.CreatePost; success template via format.FormatPostInfo of the
// re-fetched post. Error wrap: "Failed to create post: {msg}".
func (h *handlers) createPost(ctx context.Context, _ *mcp.CallToolRequest, args CreatePostArgs) (*mcp.CallToolResult, any, error) {
	if !h.cfg.WriteCredsConfigured {
		return nil, nil, errors.New(ErrUserAuthRequired)
	}
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	post, err := h.client.CreatePost(ctx, args.Subreddit, args.Title, args.Content, args.IsSelf)
	if err != nil {
		return toolErr("Failed to create post", err)
	}
	info := format.FormatPostInfo(post)
	return textResult(fmt.Sprintf(`# Post Created Successfully

## Post Details
- Title: %s
- Subreddit: r/%s
- Type: %s
- Link: %s

Your post has been successfully submitted to r/%s.`,
		info.Title, args.Subreddit, info.Type, info.Links.FullPost, args.Subreddit))
}

// replyToPost — .spec/tools.md §2.12: WRITE. Gate, then client.ReplyToPost;
// success echoes args.PostID as given and the configured username. Error
// wrap: "Failed to reply: {msg}".
func (h *handlers) replyToPost(ctx context.Context, _ *mcp.CallToolRequest, args ReplyToPostArgs) (*mcp.CallToolResult, any, error) {
	if !h.cfg.WriteCredsConfigured {
		return nil, nil, errors.New(ErrUserAuthRequired)
	}
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	comment, err := h.client.ReplyToPost(ctx, args.PostID, args.Content)
	if err != nil {
		return toolErr("Failed to reply", err)
	}
	return textResult(fmt.Sprintf(`# Reply Posted Successfully

## Comment Details
- Posted to: %s
- Author: u/%s
- Comment ID: %s

Your reply has been successfully posted.`,
		args.PostID, h.cfg.Username, comment.ID))
}

// deletePost — .spec/tools.md §2.13: WRITE. Gate, then client.DeletePost;
// success echoes args.ThingID as given. Error wrap: "Failed to delete post: {msg}".
func (h *handlers) deletePost(ctx context.Context, _ *mcp.CallToolRequest, args DeletePostArgs) (*mcp.CallToolResult, any, error) {
	if !h.cfg.WriteCredsConfigured {
		return nil, nil, errors.New(ErrUserAuthRequired)
	}
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	if err := h.client.DeletePost(ctx, args.ThingID); err != nil {
		return toolErr("Failed to delete post", err)
	}
	return textResult(fmt.Sprintf(`# Post Deleted Successfully

The post %s has been permanently deleted from Reddit.

**Note**: This action cannot be undone. The post content has been removed and cannot be recovered.`,
		args.ThingID))
}

// deleteComment — .spec/tools.md §2.14: WRITE. Gate, then the decisions §3
// guard (t3_-prefixed input → clear error, never "t1_t3_…"), then
// client.DeleteComment. Error wrap: "Failed to delete comment: {msg}".
func (h *handlers) deleteComment(ctx context.Context, _ *mcp.CallToolRequest, args DeleteCommentArgs) (*mcp.CallToolResult, any, error) {
	if !h.cfg.WriteCredsConfigured {
		return nil, nil, errors.New(ErrUserAuthRequired)
	}
	if strings.HasPrefix(args.ThingID, "t3_") {
		return toolErr("Failed to delete comment", commentThingIDError(args.ThingID))
	}
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	if err := h.client.DeleteComment(ctx, args.ThingID); err != nil {
		return toolErr("Failed to delete comment", err)
	}
	return textResult(fmt.Sprintf(`# Comment Deleted Successfully

The comment %s has been permanently deleted from Reddit.

**Note**: This action cannot be undone. The comment content has been removed and cannot be recovered.`,
		args.ThingID))
}

// editPost — .spec/tools.md §2.15: WRITE. Gate, then client.EditPost. Error
// wrap: "Failed to edit post: {msg}".
func (h *handlers) editPost(ctx context.Context, _ *mcp.CallToolRequest, args EditPostArgs) (*mcp.CallToolResult, any, error) {
	if !h.cfg.WriteCredsConfigured {
		return nil, nil, errors.New(ErrUserAuthRequired)
	}
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	if err := h.client.EditPost(ctx, args.ThingID, args.NewText); err != nil {
		return toolErr("Failed to edit post", err)
	}
	return textResult(fmt.Sprintf(`# Post Edited Successfully

The post %s has been updated with your new content.

**Note**:
- Only self (text) posts can be edited
- Post titles cannot be edited
- Link posts cannot be edited
- An "edited" marker will appear on your post`,
		args.ThingID))
}

// editComment — .spec/tools.md §2.16: WRITE. Gate, then the decisions §3
// guard (t3_-prefixed input → clear error), then client.EditComment. Error
// wrap: "Failed to edit comment: {msg}".
func (h *handlers) editComment(ctx context.Context, _ *mcp.CallToolRequest, args EditCommentArgs) (*mcp.CallToolResult, any, error) {
	if !h.cfg.WriteCredsConfigured {
		return nil, nil, errors.New(ErrUserAuthRequired)
	}
	if strings.HasPrefix(args.ThingID, "t3_") {
		return toolErr("Failed to edit comment", commentThingIDError(args.ThingID))
	}
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	if err := h.client.EditComment(ctx, args.ThingID, args.NewText); err != nil {
		return toolErr("Failed to edit comment", err)
	}
	return textResult(fmt.Sprintf(`# Comment Edited Successfully

The comment %s has been updated with your new content.

**Note**: An "edited" marker will appear on your comment to show it has been modified.`,
		args.ThingID))
}

// getPostComments — .spec/tools.md §2.17: empty post_id or subreddit → error
// "post_id and subreddit are required" (empty strings pass schema validation).
// A leading "t3_" on post_id is stripped (decisions §3). Then
// client.GetPostComments; header + per-comment blocks with "└─" depth markers
// capped at 3 (depth-0 lines keep a leading space). Error wrap:
// "Failed to get comments: {msg}".
func (h *handlers) getPostComments(ctx context.Context, _ *mcp.CallToolRequest, args GetPostCommentsArgs) (*mcp.CallToolResult, any, error) {
	if args.PostID == "" || args.Subreddit == "" {
		return nil, nil, errors.New("post_id and subreddit are required")
	}
	if h.client == nil {
		return nil, nil, errNotInitialized
	}
	result, err := h.client.GetPostComments(ctx, reddit.StripPostPrefix(args.PostID), args.Subreddit, reddit.PostCommentsOptions{
		Sort:  args.Sort,
		Limit: int(args.Limit),
	})
	if err != nil {
		return toolErr("Failed to get comments", err)
	}
	post := result.Post
	header := fmt.Sprintf(`# Comments for: %s

**Post by u/%s in r/%s**
- Score: %s | Comments: %s
- Posted: %s

---

`,
		post.Title, post.Author, post.Subreddit,
		format.FormatNumber(post.Score), format.FormatNumber(post.NumComments),
		format.FormatLocaleDateTime(post.CreatedUTC))
	if len(result.Comments) == 0 {
		return textResult(header + "No comments found for this post.")
	}
	blocks := make([]string, len(result.Comments))
	for i, c := range result.Comments {
		badges := ""
		if c.IsSubmitter {
			badges += " **[OP]**"
		}
		if c.Edited {
			badges += " *(edited)*"
		}
		blocks[i] = fmt.Sprintf("%s **u/%s**%s (%s points)\n\n%s\n\n---",
			commentIndent(c.Depth), c.Author, badges, format.FormatNumber(c.Score), c.Body)
	}
	return textResult(header + strings.Join(blocks, "\n\n"))
}
