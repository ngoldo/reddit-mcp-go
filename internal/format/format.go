// Package format implements the Reddit response formatters.
// Contract: .spec/formatters.md — all label strings are VERBATIM and
// all thresholds use strict comparisons exactly as written.
//
// Design decisions (.spec/formatters.md §1.4, §7;
// .spec/decisions.md §11, §12, §18, §19):
//
//   - Analysis helpers return []string (one insight per element).
//     JoinInsights produces the "\n  - "-joined intermediate string, and
//     RenderBulletList produces the tool layer's "- x\n- y" rendering (an
//     empty list renders "" — the dangling "- " bullet is omitted per
//     decisions §12).
//   - FormatLocaleDateTime emits the fixed en-US pattern
//     "1/2/2006, 3:04:05 PM" in UTC, pinned independent of host locale/TZ.
//   - GetBestEngagementTime uses the LOCAL server hour (time.Local).
//   - Truncation counts RUNES; near the boundary this only differs for
//     astral-plane characters — accepted.
//   - Activity-ratio divisions guard subscribers == 0 by skipping the ratio
//     labels entirely (decisions §11; no Infinity/NaN labels).
package format

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/ngoldo/reddit-mcp-go/internal/reddit"
)

// Verbatim fallback strings (.spec/formatters.md §2.5, §2.7, §2.8).
const (
	FallbackRecommendation  = "Maintain your balanced engagement across Reddit"
	FallbackEngagementTip   = "Regular engagement recommended to maintain community presence"
	FallbackCommentAnalysis = "Standard engagement with discussion"
)

// timeNow is the wall clock used for age derivations (FormatUserInfo,
// FormatSubredditInfo). Overridable in tests for deterministic ages.
var timeNow = time.Now

// ---------------------------------------------------------------------------
// Formatted output shapes.
// ---------------------------------------------------------------------------

// UserInfo is the FormatUserInfo result.
type UserInfo struct {
	Username     string
	CommentKarma int
	PostKarma    int // = LinkKarma
	TotalKarma   int
	// AccountStatus collects, in order: "Moderator", "Reddit Gold Member",
	// "Reddit Employee"; all false → ["Regular User"].
	AccountStatus  []string
	AccountCreated string // FormatTimestamp(CreatedUTC)
	ProfileURL     string
	// ActivityAnalysis / Recommendations are insight lists (never empty —
	// both helpers have an always-present branch or a fallback).
	ActivityAnalysis []string
	Recommendations  []string
}

// PostStats is the raw stats block of PostInfo.
type PostStats struct {
	Score       int
	UpvoteRatio float64
	Comments    int
}

// PostMetadata is the metadata block of PostInfo.
type PostMetadata struct {
	Posted string // FormatTimestamp(CreatedUTC)
	// Flags, in order: "NSFW" (Over18), "Spoiler" (Spoiler == true),
	// "Edited" (Edited). MAY be empty (tool prints "None" then).
	Flags []string
	Flair string // LinkFlairText or "None"
}

// PostLinks is the links block of PostInfo.
type PostLinks struct {
	FullPost  string // "https://reddit.com" + Permalink
	ShortLink string // "https://redd.it/" + ID
}

// PostInfo is the FormatPostInfo result.
type PostInfo struct {
	Title  string
	Type   string // "Text Post" | "Link Post"
	Author string
	// Content: Selftext (self) or URL (link), truncated per TruncateContent.
	Content  string
	Stats    PostStats
	Metadata PostMetadata
	Links    PostLinks
	// EngagementAnalysis MAY be empty (tool layer omits the bullet line then,
	// per decisions §12).
	EngagementAnalysis []string
	BestTimeToEngage   string
}

// SubredditStats is the stats block of SubredditInfo. ActiveUsers is nil
// when unknown (renders the literal "Unknown").
type SubredditStats struct {
	Subscribers int
	ActiveUsers *int
}

// SubredditDescription is the description block of SubredditInfo.
type SubredditDescription struct {
	Short string // PublicDescription, NEVER truncated
	Full  string // Description, truncated per TruncateContent
}

// SubredditMetadata is the metadata block of SubredditInfo.
type SubredditMetadata struct {
	Created string // FormatTimestamp(CreatedUTC)
	// Flags, in order: "NSFW" (Over18), "Type: {SubredditType}" when set;
	// empty → ["None"] (note: unlike PostMetadata.Flags, never empty).
	Flags []string
}

// SubredditLinks is the links block of SubredditInfo.
type SubredditLinks struct {
	Subreddit string // "https://reddit.com" + URL
	Wiki      string // "https://reddit.com/r/" + DisplayName + "/wiki"
}

// SubredditInfo is the FormatSubredditInfo result.
type SubredditInfo struct {
	Name        string
	Title       string
	Stats       SubredditStats
	Description SubredditDescription
	Metadata    SubredditMetadata
	Links       SubredditLinks
	// CommunityAnalysis MAY be empty; EngagementTips never is (fallback).
	CommunityAnalysis []string
	EngagementTips    []string
}

// CommentStats is the stats block of CommentInfo.
type CommentStats struct {
	Score            int
	Controversiality int
}

// CommentContext is the context block of CommentInfo.
type CommentContext struct {
	Subreddit string
	Thread    string // SubmissionTitle
}

// CommentMetadata is the metadata block of CommentInfo.
type CommentMetadata struct {
	Posted string
}

// CommentInfo is the FormatCommentInfo result. NOT used by any live tool
// (provided as a library helper only — .spec/formatters.md §2.12).
type CommentInfo struct {
	Author string
	// Flags, in order: "Edited", "OP"; empty → ["None"].
	Flags           []string
	Content         string // Body truncated per TruncateContent
	Stats           CommentStats
	Context         CommentContext
	Metadata        CommentMetadata
	Link            string // "https://reddit.com" + Permalink
	CommentAnalysis []string
}

// SimplePost is the FormatPost result. NOT used by any live tool
// (.spec/formatters.md §2.13).
type SimplePost struct {
	Title       string
	Author      string
	Subreddit   string
	Score       int
	UpvoteRatio int // round(ratio*100) — integer percent
	NumComments int
	CreatedAt   string // FormatTimestamp
	Selftext    string
	Permalink   string // raw, no host prefix
	NSFW        bool
	Spoiler     bool
}

// ---------------------------------------------------------------------------
// Formatting primitives (.spec/formatters.md §1).
// ---------------------------------------------------------------------------

// maxJSDateSeconds is the representable timestamp range (±8.64e15 ms) in
// seconds. Outside it, FormatTimestamp falls back to the numeric string form.
const maxJSDateSeconds = 8.64e12

// epochToTime converts fractional epoch seconds to a time.Time, truncating
// the millisecond value toward zero, so e.g. -0.5s renders as 23:59:59.500 →
// second 23:59:59.
func epochToTime(epochSeconds float64) time.Time {
	ms := int64(epochSeconds * 1000)
	sec, rem := ms/1000, ms%1000
	if rem < 0 {
		sec--
		rem += 1000
	}
	return time.Unix(sec, rem*int64(time.Millisecond))
}

// inJSDateRange reports whether the value is a finite, representable
// timestamp.
func inJSDateRange(epochSeconds float64) bool {
	return !math.IsNaN(epochSeconds) && math.Abs(epochSeconds) <= maxJSDateSeconds
}

// FormatTimestamp renders epoch SECONDS as "YYYY-MM-DD HH:MM:SS UTC"
// (zero-padded, no milliseconds). Pinned: FormatTimestamp(0) ==
// "1970-01-01 00:00:00 UTC". Negative timestamps work (-1 →
// "1969-12-31 23:59:59 UTC"). Go: time.Unix(sec, 0).UTC().
func FormatTimestamp(epochSeconds float64) string {
	if !inJSDateRange(epochSeconds) {
		// Fallback to the numeric string form when the value is NaN or out of
		// the representable range. Unreachable for real Reddit data.
		return strconv.FormatFloat(epochSeconds, 'f', -1, 64)
	}
	return epochToTime(epochSeconds).UTC().Format("2006-01-02 15:04:05") + " UTC"
}

// FormatNumber renders an integer with en-US comma grouping
// (1234567 → "1,234,567"; -1234 → "-1,234"). Pinned to en-US explicitly —
// never the host locale. Hand-roll the grouping (stdlib only).
func FormatNumber(n int) string {
	s := strconv.Itoa(n)
	sign := ""
	if s[0] == '-' {
		sign, s = "-", s[1:]
	}
	if len(s) <= 3 {
		return sign + s
	}
	var b strings.Builder
	b.WriteString(sign)
	head := len(s) % 3
	if head == 0 {
		head = 3
	}
	b.WriteString(s[:head])
	for i := head; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// FormatPercent renders (ratio*100) with exactly one decimal place
// (0.985 → "98.5"), i.e. strconv.FormatFloat(ratio*100, 'f', 1, 64).
func FormatPercent(ratio float64) string {
	return strconv.FormatFloat(ratio*100, 'f', 1, 64)
}

// FormatLocaleDateTime renders the "Posted:" lines for get_user_posts,
// get_user_comments, search_reddit, and get_post_comments. DECISION: fixed
// en-US pattern "1/2/2006, 3:04:05 PM" rendered in UTC.
func FormatLocaleDateTime(epochSeconds float64) string {
	if !inJSDateRange(epochSeconds) {
		return strconv.FormatFloat(epochSeconds, 'f', -1, 64)
	}
	return epochToTime(epochSeconds).UTC().Format("1/2/2006, 3:04:05 PM")
}

// truncateRunes implements both truncation rules: when the rune length
// exceeds 300, keep the first `keep` runes and append "...".
func truncateRunes(s string, keep int) string {
	r := []rune(s)
	if len(r) > 300 {
		return string(r[:keep]) + "..."
	}
	return s
}

// TruncateContent is the FORMATTER truncation rule: if the rune length
// exceeds 300, return the first 297 runes + "..." (result exactly 300).
// Applied to PostInfo.Content, SubredditInfo.Description.Full,
// CommentInfo.Content.
func TruncateContent(s string) string {
	return truncateRunes(s, 297)
}

// TruncateCommentBody is the TOOL-LAYER truncation rule used ONLY by
// get_user_comments: if the rune length exceeds 300, return the first 300
// runes + "..." (result exactly 303). The 297/300 inconsistency between this
// and TruncateContent is intentional — both rules are preserved deliberately.
func TruncateCommentBody(s string) string {
	return truncateRunes(s, 300)
}

// JoinInsights joins insights with the separator "\n  - " (newline, TWO
// spaces, hyphen, space). Empty slice → "".
func JoinInsights(insights []string) string {
	return strings.Join(insights, "\n  - ")
}

// RenderBulletList renders the tool layer's final markdown bullet list:
// "- " + strings.Join(insights, "\n- "). An EMPTY slice yields "" — a
// dangling "- " bullet is deliberately omitted (decisions §12: output
// cleanup; callers skip the line entirely when the list is empty).
func RenderBulletList(insights []string) string {
	if len(insights) == 0 {
		return ""
	}
	return "- " + strings.Join(insights, "\n- ")
}

// ---------------------------------------------------------------------------
// Analysis heuristics (.spec/formatters.md §2.2–§2.8). All labels verbatim;
// all comparisons strict as written.
// ---------------------------------------------------------------------------

// AnalyzeUserActivity returns, in order (never empty):
//
//	karmaRatio > 5            → "Primarily a commenter, highly engaged in discussions"
//	karmaRatio < 0.2          → "Content creator, focuses on sharing posts"
//	otherwise                 → "Balanced participation in both posting and commenting"
//	accountAgeDays < 30       → "New user, still exploring Reddit"
//	accountAgeDays > 1825     → "Long-time Redditor with extensive platform experience"
//	isMod                     → "Community leader who helps maintain subreddit quality"
func AnalyzeUserActivity(karmaRatio float64, isMod bool, accountAgeDays float64) []string {
	var insights []string
	switch {
	case karmaRatio > 5:
		insights = append(insights, "Primarily a commenter, highly engaged in discussions")
	case karmaRatio < 0.2:
		insights = append(insights, "Content creator, focuses on sharing posts")
	default:
		insights = append(insights, "Balanced participation in both posting and commenting")
	}
	if accountAgeDays < 30 {
		insights = append(insights, "New user, still exploring Reddit")
	} else if accountAgeDays > 1825 {
		insights = append(insights, "Long-time Redditor with extensive platform experience")
	}
	if isMod {
		insights = append(insights, "Community leader who helps maintain subreddit quality")
	}
	return insights
}

// AnalyzePostEngagement returns two independent chains, in order (MAY be
// empty):
//
//	Chain A: score > 1000 && ratio > 0.95 → "Highly successful post with strong community approval"
//	  else score > 100 && ratio > 0.8     → "Well-received post with good engagement"
//	  else ratio < 0.5                    → "Controversial post that sparked debate"
//	Chain B: numComments > 100            → "Generated significant discussion"
//	  else numComments > score*0.5        → "Highly discussable content with active comment section"
//	  else numComments == 0               → "Yet to receive community interaction"
//
// score*0.5 is float math (score may be negative).
func AnalyzePostEngagement(score int, upvoteRatio float64, numComments int) []string {
	var insights []string
	if score > 1000 && upvoteRatio > 0.95 {
		insights = append(insights, "Highly successful post with strong community approval")
	} else if score > 100 && upvoteRatio > 0.8 {
		insights = append(insights, "Well-received post with good engagement")
	} else if upvoteRatio < 0.5 {
		insights = append(insights, "Controversial post that sparked debate")
	}
	if numComments > 100 {
		insights = append(insights, "Generated significant discussion")
	} else if float64(numComments) > float64(score)*0.5 {
		insights = append(insights, "Highly discussable content with active comment section")
	} else if numComments == 0 {
		insights = append(insights, "Yet to receive community interaction")
	}
	return insights
}

// AnalyzeSubredditHealth returns three independent groups (size, activity,
// age), in order (MAY be empty). activeUsers == nil skips the activity
// group entirely.
//
//	subscribers > 1000000 → "Major subreddit with massive following"
//	  else > 100000       → "Well-established community"
//	  else < 1000         → "Niche community, potential for growth"
//	ratio = activeUsers/subscribers (float64 division). DECISION (§11):
//	  subscribers == 0 skips the ratio labels entirely (no Infinity/NaN
//	  labels):
//	  ratio > 0.1  → "Highly active community with strong engagement"
//	  ratio < 0.01 → "Could benefit from more community engagement initiatives"
//	ageDays > 1825 → "Mature subreddit with established culture"
//	ageDays < 90   → "New subreddit still forming its community"
func AnalyzeSubredditHealth(subscribers int, activeUsers *int, ageDays float64) []string {
	var insights []string
	if subscribers > 1000000 {
		insights = append(insights, "Major subreddit with massive following")
	} else if subscribers > 100000 {
		insights = append(insights, "Well-established community")
	} else if subscribers < 1000 {
		insights = append(insights, "Niche community, potential for growth")
	}
	if activeUsers != nil && subscribers != 0 {
		ratio := float64(*activeUsers) / float64(subscribers)
		if ratio > 0.1 {
			insights = append(insights, "Highly active community with strong engagement")
		} else if ratio < 0.01 {
			insights = append(insights, "Could benefit from more community engagement initiatives")
		}
	}
	if ageDays > 1825 {
		insights = append(insights, "Mature subreddit with established culture")
	} else if ageDays < 90 {
		insights = append(insights, "New subreddit still forming its community")
	}
	return insights
}

// GetUserRecommendations returns, in order; when nothing matched, returns
// []string{FallbackRecommendation}:
//
//	karmaRatio > 5        → "Consider creating more posts to share your expertise"
//	else karmaRatio < 0.2 → "Engage more in discussions to build community connections"
//	accountAgeDays < 30   → "Explore popular subreddits in your areas of interest"
//	                        AND "Read community guidelines before posting"
//	isMod                 → "Share moderation insights with other community leaders"
func GetUserRecommendations(karmaRatio float64, isMod bool, accountAgeDays float64) []string {
	var recs []string
	if karmaRatio > 5 {
		recs = append(recs, "Consider creating more posts to share your expertise")
	} else if karmaRatio < 0.2 {
		recs = append(recs, "Engage more in discussions to build community connections")
	}
	if accountAgeDays < 30 {
		recs = append(recs,
			"Explore popular subreddits in your areas of interest",
			"Read community guidelines before posting")
	}
	if isMod {
		recs = append(recs, "Share moderation insights with other community leaders")
	}
	if len(recs) == 0 {
		return []string{FallbackRecommendation}
	}
	return recs
}

// GetBestEngagementTime buckets the post's creation hour. DECISION: uses the
// LOCAL server hour — time.Unix(int64(createdUTC), 0).Local().Hour():
//
//	14 <= h <= 18      → "Posted during peak engagement hours (2 PM - 6 PM), good timing!"
//	h >= 23 || h <= 5  → "Consider posting during more active hours (morning to evening)"
//	otherwise          → "Posted during moderate activity hours, timing could be optimized"
func GetBestEngagementTime(createdUTC float64) string {
	h := epochToTime(createdUTC).Local().Hour()
	switch {
	case h >= 14 && h <= 18:
		return "Posted during peak engagement hours (2 PM - 6 PM), good timing!"
	case h >= 23 || h <= 5:
		return "Consider posting during more active hours (morning to evening)"
	default:
		return "Posted during moderate activity hours, timing could be optimized"
	}
}

// GetSubredditEngagementTips returns size tips then the activity tip; when
// nothing matched, []string{FallbackEngagementTip}:
//
//	Subscribers > 1000000 → "Post during peak hours for maximum visibility"
//	                        AND "Ensure content is highly polished due to high competition"
//	else Subscribers < 1000 → "Engage actively to help grow the community"
//	                          AND "Consider cross-posting to related larger subreddits"
//	ActiveUserCount set && ratio > 0.1 → "Quick responses recommended due to high activity"
func GetSubredditEngagementTips(sub reddit.Subreddit) []string {
	var tips []string
	if sub.Subscribers > 1000000 {
		tips = append(tips,
			"Post during peak hours for maximum visibility",
			"Ensure content is highly polished due to high competition")
	} else if sub.Subscribers < 1000 {
		tips = append(tips,
			"Engage actively to help grow the community",
			"Consider cross-posting to related larger subreddits")
	}
	// Decisions §11: Subscribers == 0 skips the ratio tip (no Infinity).
	if sub.ActiveUserCount != nil && sub.Subscribers != 0 &&
		float64(*sub.ActiveUserCount)/float64(sub.Subscribers) > 0.1 {
		tips = append(tips, "Quick responses recommended due to high activity")
	}
	if len(tips) == 0 {
		return []string{FallbackEngagementTip}
	}
	return tips
}

// AnalyzeCommentImpact returns, in order; when nothing matched,
// []string{FallbackCommentAnalysis}:
//
//	score > 100    → "Highly upvoted comment with significant community agreement"
//	else score < 0 → "Controversial or contested viewpoint"
//	isEdited       → "Refined for clarity or accuracy"
//	isOP           → "Author's perspective adds context to original post"
func AnalyzeCommentImpact(score int, isEdited, isOP bool) []string {
	var insights []string
	if score > 100 {
		insights = append(insights, "Highly upvoted comment with significant community agreement")
	} else if score < 0 {
		insights = append(insights, "Controversial or contested viewpoint")
	}
	if isEdited {
		insights = append(insights, "Refined for clarity or accuracy")
	}
	if isOP {
		insights = append(insights, "Author's perspective adds context to original post")
	}
	if len(insights) == 0 {
		return []string{FallbackCommentAnalysis}
	}
	return insights
}

// ---------------------------------------------------------------------------
// Formatter entry points (.spec/formatters.md §2.9–§2.13).
// ---------------------------------------------------------------------------

// nowEpochSeconds returns the current time as fractional epoch seconds.
func nowEpochSeconds() float64 {
	return float64(timeNow().UnixMilli()) / 1000
}

// FormatUserInfo derives (.spec/formatters.md §2.9):
// accountAgeDays = (now_epoch_seconds - CreatedUTC) / 86400 (fractional);
// karmaRatio = CommentKarma / (LinkKarma == 0 ? 1 : LinkKarma) — divisor
// replaced ONLY when LinkKarma is exactly 0 (negative LinkKarma used as-is).
func FormatUserInfo(user reddit.User) UserInfo {
	accountAgeDays := (nowEpochSeconds() - user.CreatedUTC) / 86400
	divisor := user.LinkKarma
	if divisor == 0 {
		divisor = 1
	}
	karmaRatio := float64(user.CommentKarma) / float64(divisor)

	var status []string
	if user.IsMod {
		status = append(status, "Moderator")
	}
	if user.IsGold {
		status = append(status, "Reddit Gold Member")
	}
	if user.IsEmployee {
		status = append(status, "Reddit Employee")
	}
	if len(status) == 0 {
		status = []string{"Regular User"}
	}

	return UserInfo{
		Username:         user.Name,
		CommentKarma:     user.CommentKarma,
		PostKarma:        user.LinkKarma,
		TotalKarma:       user.TotalKarma,
		AccountStatus:    status,
		AccountCreated:   FormatTimestamp(user.CreatedUTC),
		ProfileURL:       user.ProfileURL,
		ActivityAnalysis: AnalyzeUserActivity(karmaRatio, user.IsMod, accountAgeDays),
		Recommendations:  GetUserRecommendations(karmaRatio, user.IsMod, accountAgeDays),
	}
}

// FormatPostInfo derives (.spec/formatters.md §2.10): Type "Text Post"
// (IsSelf) / "Link Post"; Content from Selftext/URL truncated; flags
// NSFW/Spoiler/Edited; Flair = LinkFlairText or "None"; links per PostLinks
// docs; EngagementAnalysis + BestTimeToEngage from the helpers above.
func FormatPostInfo(post reddit.Post) PostInfo {
	postType := "Link Post"
	content := post.URL
	if post.IsSelf {
		postType = "Text Post"
		content = post.Selftext
	}

	var flags []string
	if post.Over18 {
		flags = append(flags, "NSFW")
	}
	if post.Spoiler {
		flags = append(flags, "Spoiler")
	}
	if post.Edited {
		flags = append(flags, "Edited")
	}

	flair := "None"
	if post.LinkFlairText != nil {
		flair = *post.LinkFlairText
	}

	return PostInfo{
		Title:   post.Title,
		Type:    postType,
		Author:  post.Author,
		Content: TruncateContent(content),
		Stats: PostStats{
			Score:       post.Score,
			UpvoteRatio: post.UpvoteRatio,
			Comments:    post.NumComments,
		},
		Metadata: PostMetadata{
			Posted: FormatTimestamp(post.CreatedUTC),
			Flags:  flags,
			Flair:  flair,
		},
		Links: PostLinks{
			FullPost:  "https://reddit.com" + post.Permalink,
			ShortLink: "https://redd.it/" + post.ID,
		},
		EngagementAnalysis: AnalyzePostEngagement(post.Score, post.UpvoteRatio, post.NumComments),
		BestTimeToEngage:   GetBestEngagementTime(post.CreatedUTC),
	}
}

// FormatSubredditInfo derives (.spec/formatters.md §2.11): ageDays from
// CreatedUTC; flags NSFW + "Type: {SubredditType}" (empty → ["None"]);
// Description.Short never truncated, Full truncated; links per
// SubredditLinks docs; analysis + tips from helpers.
func FormatSubredditInfo(sub reddit.Subreddit) SubredditInfo {
	ageDays := (nowEpochSeconds() - sub.CreatedUTC) / 86400

	var flags []string
	if sub.Over18 {
		flags = append(flags, "NSFW")
	}
	if sub.SubredditType != "" {
		flags = append(flags, "Type: "+sub.SubredditType)
	}
	if len(flags) == 0 {
		flags = []string{"None"}
	}

	return SubredditInfo{
		Name:  sub.DisplayName,
		Title: sub.Title,
		Stats: SubredditStats{
			Subscribers: sub.Subscribers,
			ActiveUsers: sub.ActiveUserCount,
		},
		Description: SubredditDescription{
			Short: sub.PublicDescription,
			Full:  TruncateContent(sub.Description),
		},
		Metadata: SubredditMetadata{
			Created: FormatTimestamp(sub.CreatedUTC),
			Flags:   flags,
		},
		Links: SubredditLinks{
			Subreddit: "https://reddit.com" + sub.URL,
			Wiki:      "https://reddit.com/r/" + sub.DisplayName + "/wiki",
		},
		CommunityAnalysis: AnalyzeSubredditHealth(sub.Subscribers, sub.ActiveUserCount, ageDays),
		EngagementTips:    GetSubredditEngagementTips(sub),
	}
}

// FormatCommentInfo (.spec/formatters.md §2.12 — exported but unused by any
// live tool).
func FormatCommentInfo(c reddit.Comment) CommentInfo {
	var flags []string
	if c.Edited {
		flags = append(flags, "Edited")
	}
	if c.IsSubmitter {
		flags = append(flags, "OP")
	}
	if len(flags) == 0 {
		flags = []string{"None"}
	}

	return CommentInfo{
		Author:  c.Author,
		Flags:   flags,
		Content: TruncateContent(c.Body),
		Stats: CommentStats{
			Score:            c.Score,
			Controversiality: c.Controversiality,
		},
		Context: CommentContext{
			Subreddit: c.Subreddit,
			Thread:    c.SubmissionTitle,
		},
		Metadata:        CommentMetadata{Posted: FormatTimestamp(c.CreatedUTC)},
		Link:            "https://reddit.com" + c.Permalink,
		CommentAnalysis: AnalyzeCommentImpact(c.Score, c.Edited, c.IsSubmitter),
	}
}

// FormatPost (.spec/formatters.md §2.13 — exported but unused by any live
// tool). UpvoteRatio = round(ratio*100) to integer (half rounds up; ratio is
// never negative so math.Round is exact).
func FormatPost(p reddit.Post) SimplePost {
	return SimplePost{
		Title:       p.Title,
		Author:      p.Author,
		Subreddit:   p.Subreddit,
		Score:       p.Score,
		UpvoteRatio: int(math.Round(p.UpvoteRatio * 100)),
		NumComments: p.NumComments,
		CreatedAt:   FormatTimestamp(p.CreatedUTC),
		Selftext:    p.Selftext,
		Permalink:   p.Permalink,
		NSFW:        p.Over18,
		Spoiler:     p.Spoiler,
	}
}
