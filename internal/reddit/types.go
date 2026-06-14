package reddit

// Post is the domain post, mapped from Reddit wire JSON by parsePostData
// (.spec/client.md §4):
//
//	ID            <- id            (bare id, no t3_ prefix)
//	Title         <- title
//	Author        <- author
//	Subreddit     <- subreddit
//	Selftext      <- selftext
//	URL           <- url
//	Score         <- score
//	UpvoteRatio   <- upvote_ratio
//	NumComments   <- num_comments
//	CreatedUTC    <- created_utc   (epoch seconds; Reddit sends a float)
//	Over18        <- over_18
//	Spoiler       <- spoiler
//	Edited        <- edited  (wire is false or an epoch float — any number → true)
//	IsSelf        <- is_self
//	LinkFlairText <- link_flair_text (wire null → nil; renders "None")
//	Permalink     <- permalink     (path only, e.g. /r/x/comments/...)
//
// Kind is the Reddit result-kind discriminator ("t3" post, "t5" subreddit,
// "t2" user). It is populated ONLY by SearchReddit — which can return mixed
// kinds in one listing — so the search renderer can pick the right template
// per child instead of per requested type (decisions §4). All other
// Post-producing paths leave it at its zero value "".
type Post struct {
	Kind          string
	ID            string
	Title         string
	Author        string
	Subreddit     string
	Selftext      string
	URL           string
	Score         int
	UpvoteRatio   float64
	NumComments   int
	CreatedUTC    float64
	Over18        bool
	Spoiler       bool
	Edited        bool
	IsSelf        bool
	LinkFlairText *string
	Permalink     string
}

// Comment is the domain comment.
//
// Depth and ParentID are populated ONLY by GetPostComments (tree flattening);
// GetUserComments and ReplyToPost leave them at their zero values.
// SubmissionTitle is the parent post's title in GetPostComments, and
// link_title (or "" when absent) in GetUserComments/ReplyToPost.
type Comment struct {
	ID               string
	Author           string
	Body             string
	Score            int
	Controversiality int
	Subreddit        string
	SubmissionTitle  string
	CreatedUTC       float64
	Edited           bool
	IsSubmitter      bool
	Permalink        string
	Depth            int
	ParentID         string
}

// User maps /user/{name}/about.json (.spec/client.md §4 getUser):
// TotalKarma = total_karma when present, otherwise comment_karma + link_karma;
// ProfileURL = "https://reddit.com/user/" + name.
type User struct {
	Name         string
	ID           string
	CommentKarma int
	LinkKarma    int
	TotalKarma   int
	IsMod        bool
	IsGold       bool
	IsEmployee   bool
	CreatedUTC   float64
	ProfileURL   string
}

// Subreddit maps /r/{name}/about.json (.spec/client.md §4 getSubredditInfo).
// ActiveUserCount is nil when the wire value is null/absent (renders
// "Unknown").
type Subreddit struct {
	DisplayName       string
	Title             string
	Description       string
	PublicDescription string
	Subscribers       int
	ActiveUserCount   *int
	CreatedUTC        float64
	Over18            bool
	SubredditType     string
	URL               string
}

// PostComments is the GetPostComments result: the post plus its comment tree
// flattened depth-first pre-order (.spec/client.md §4 getPostComments).
type PostComments struct {
	Post     Post
	Comments []Comment
}

// UserPostsOptions are the GetUserPosts options. Client-level defaults
// (applied by the implementation when fields are zero): Sort "new",
// TimeFilter "all", Limit 25. The MCP tool layer always passes explicit
// values (tool defaults: sort "new", time_filter "all", limit 10).
type UserPostsOptions struct {
	Sort       string
	TimeFilter string
	Limit      int
}

// UserCommentsOptions are the GetUserComments options. Same defaults as
// UserPostsOptions.
type UserCommentsOptions struct {
	Sort       string
	TimeFilter string
	Limit      int
}

// SearchOptions are the SearchReddit options. Client-level defaults:
// Sort "relevance", TimeFilter "all", Limit 25, Type "link"; Subreddit ""
// means a site-wide search (no restrict_sr).
type SearchOptions struct {
	Subreddit  string
	Sort       string
	TimeFilter string
	Limit      int
	Type       string
}

// PostCommentsOptions are the GetPostComments options. Client-level defaults:
// Sort "best", Limit 100. Limit is passed to the Reddit API only; the
// flattened slice is NOT truncated client-side.
type PostCommentsOptions struct {
	Sort  string
	Limit int
}
