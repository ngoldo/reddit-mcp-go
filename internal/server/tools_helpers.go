package server

// Tool-layer rendering helpers shared by the handlers in tools.go.
// Templates and label strings come from .spec/tools.md §2 /
// .spec/formatters.md §3; deliberate behaviors are the ones enumerated in
// .spec/decisions.md (§3 thing-ID guards, §8 home-feed labeling, §12 dangling
// bullet omission).

import (
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ngoldo/reddit-mcp-go/internal/format"
	"github.com/ngoldo/reddit-mcp-go/internal/reddit"
)

// errNotInitialized is returned by every tool except test_connection
// when the client is absent.
var errNotInitialized = errors.New("Reddit client not initialized")

// textResult wraps a tool's markdown output as a single text content block
// (server.go design decision 4).
func textResult(text string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}, nil, nil
}

// toolErr produces the handler-level "Failed to <action>: {msg}" error triple
// (decisions §2: no outer wrapper prefix is added; the doubled
// "Failed to X: Failed to X for Y: …" nesting from wrapping client errors is
// kept as-is).
func toolErr(action string, err error) (*mcp.CallToolResult, any, error) {
	return nil, nil, fmt.Errorf("%s: %w", action, err)
}

// feedLocation labels the subreddit argument in empty-result messages.
// decisions §8: an empty string is the home feed everywhere, labeled
// lowercase "home feed".
func feedLocation(subreddit string) string {
	if subreddit == "" {
		return "home feed"
	}
	return "r/" + subreddit
}

// feedHeading labels the subreddit argument in headings — capitalized
// "Home Feed" for the home feed (.spec/tools.md §2.6–2.7).
func feedHeading(subreddit string) string {
	if subreddit == "" {
		return "Home Feed"
	}
	return "r/" + subreddit
}

// browseTimeSuffix is ", {time_filter}" ONLY for the top and controversial
// sorts, else empty (.spec/tools.md §2.7).
func browseTimeSuffix(sort, timeFilter string) string {
	if sort == "top" || sort == "controversial" {
		return ", " + timeFilter
	}
	return ""
}

// listPostFlags renders the BOLD list-tool title flags, in order:
// "**NSFW**" (over18) then "**Spoiler**" (spoiler) — used by get_user_posts
// and search_reddit (.spec/formatters.md §3.3, §3.10). Distinct from the
// plain comma-joined metadata flags of get_reddit_post.
func listPostFlags(p reddit.Post) []string {
	var flags []string
	if p.Over18 {
		flags = append(flags, "**NSFW**")
	}
	if p.Spoiler {
		flags = append(flags, "**Spoiler**")
	}
	return flags
}

// userCommentFlags renders the get_user_comments heading flags, in order:
// "*(edited)*" (italic) then "**OP**" (bold) (.spec/tools.md §2.4).
func userCommentFlags(c reddit.Comment) []string {
	var flags []string
	if c.Edited {
		flags = append(flags, "*(edited)*")
	}
	if c.IsSubmitter {
		flags = append(flags, "**OP**")
	}
	return flags
}

// titleWithFlags renders the heading template
// "### {n}. {title} {flags joined by space}" — including the trailing space when
// there are no flags (decisions §12 permits but does not require cleaning it).
// index is zero-based; the rendered number is 1-based.
func titleWithFlags(index int, title string, flags []string) string {
	return fmt.Sprintf("### %d. %s %s", index+1, title, strings.Join(flags, " "))
}

// bulletSection renders "## {title}" plus the re-flattened bullet list.
// decisions §12: when insights is empty the bullet line is OMITTED entirely
// (no dangling "- " bullet).
func bulletSection(title string, insights []string) string {
	if len(insights) == 0 {
		return "## " + title
	}
	return "## " + title + "\n" + format.RenderBulletList(insights)
}

// joinedFlags renders a metadata flags slice joined ", ", or "None" when
// empty (get_reddit_post "- Flags:" line, .spec/tools.md §2.5).
func joinedFlags(flags []string) string {
	if len(flags) == 0 {
		return "None"
	}
	return strings.Join(flags, ", ")
}

// formattedPostBlock is the shared get_top_posts / browse_subreddit item
// template (.spec/tools.md §2.6–2.7), built from a FormatPostInfo result:
// Posted is the UTC FormatTimestamp value and Link the short link.
func formattedPostBlock(index int, info format.PostInfo) string {
	return fmt.Sprintf(`### %d. %s
- Author: u/%s
- Score: %s (%s%% upvoted)
- Comments: %s
- Posted: %s
- Link: %s`,
		index+1, info.Title, info.Author,
		format.FormatNumber(info.Stats.Score), format.FormatPercent(info.Stats.UpvoteRatio),
		format.FormatNumber(info.Stats.Comments), info.Metadata.Posted, info.Links.ShortLink)
}

// linkSearchBlock renders one search_reddit t3 (post) result — raw fields,
// not formatPostInfo; flags as in §2.3 (.spec/tools.md §2.10, template
// verbatim).
func linkSearchBlock(index int, p reddit.Post) string {
	return fmt.Sprintf(`%s
- Subreddit: r/%s
- Author: u/%s
- Score: %s (%s%% upvoted)
- Comments: %s
- Posted: %s
- Link: https://reddit.com%s`,
		titleWithFlags(index, p.Title, listPostFlags(p)),
		p.Subreddit, p.Author,
		format.FormatNumber(p.Score), format.FormatPercent(p.UpvoteRatio),
		format.FormatNumber(p.NumComments), format.FormatLocaleDateTime(p.CreatedUTC), p.Permalink)
}

// searchResultBlock dispatches one search_reddit result to the template for
// its ACTUAL Reddit kind (Post.Kind, set by reddit.Client.SearchReddit):
// t5 → subreddit block, t2 → user block, anything else → t3 post block.
// Should a Post ever arrive without a Kind (zero value ""), the requested
// search type decides, preserving the pre-discriminator behavior. This keeps
// mixed-kind listings sensible (decisions §4) even though the frozen
// SearchReddit → []Post signature has no separate result type.
func searchResultBlock(index int, p reddit.Post, requestedType string) string {
	kind := p.Kind
	if kind == "" {
		switch requestedType {
		case "sr":
			kind = "t5"
		case "user":
			kind = "t2"
		default:
			kind = "t3"
		}
	}
	switch kind {
	case "t5":
		return subredditSearchBlock(index, p)
	case "t2":
		return userSearchBlock(index, p)
	default:
		return linkSearchBlock(index, p)
	}
}

// subredditSearchBlock renders one search_reddit type=sr result (decisions
// §4: t5 results render subreddit markdown — name, subscribers, link;
// exact template pinned in decisions §4). Field mapping from
// reddit.Client.SearchReddit:
// Subreddit=display_name, Title=title, Score=subscribers,
// Selftext=public_description, URL=full subreddit link.
func subredditSearchBlock(index int, p reddit.Post) string {
	nsfw := ""
	if p.Over18 {
		nsfw = " **NSFW**"
	}
	return fmt.Sprintf(`### %d. r/%s%s
- Title: %s
- Subscribers: %s
- Description: %s
- Link: %s`,
		index+1, p.Subreddit, nsfw, p.Title,
		format.FormatNumber(p.Score), p.Selftext, p.URL)
}

// userSearchBlock renders one search_reddit type=user result (decisions §4:
// t2 results render user markdown — name, karma, link; exact template
// pinned in decisions §4). Field mapping from reddit.Client.SearchReddit:
// Author=name, Score=total karma, URL=full profile link.
func userSearchBlock(index int, p reddit.Post) string {
	return fmt.Sprintf(`### %d. u/%s
- Karma: %s
- Link: %s`,
		index+1, p.Author, format.FormatNumber(p.Score), p.URL)
}

// commentIndent is the get_post_comments depth marker: "└─" repeated
// min(depth, 3) times; negative depth clamps to 0 (.spec/tools.md §2.17).
func commentIndent(depth int) string {
	if depth < 0 {
		depth = 0
	}
	if depth > 3 {
		depth = 3
	}
	return strings.Repeat("└─", depth)
}

// commentThingIDError is the decisions §3 guard for comment ops handed a
// t3_-prefixed (post) thing id: a clear error instead of producing a
// "t1_t3_…" double-prefixed id.
func commentThingIDError(thingID string) error {
	return fmt.Errorf("thing_id %q is a post ID (t3_ prefix); expected a comment ID (bare or t1_-prefixed)", thingID)
}
