package format

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ngoldo/reddit-mcp-go/internal/reddit"
)

// fixedNow pins timeNow for age-dependent derivations and restores it on
// cleanup. 1700000000 = 2023-11-14 22:13:20 UTC.
const fixedNowEpoch = int64(1700000000)

func pinNow(t *testing.T) {
	t.Helper()
	prev := timeNow
	timeNow = func() time.Time { return time.Unix(fixedNowEpoch, 0) }
	t.Cleanup(func() { timeNow = prev })
}

func intPtr(n int) *int { return &n }

// ---------------------------------------------------------------------------
// Primitives
// ---------------------------------------------------------------------------

func TestFormatTimestamp(t *testing.T) {
	tests := []struct {
		name string
		in   float64
		want string
	}{
		{"pinned epoch zero", 0, "1970-01-01 00:00:00 UTC"},
		{"negative one second", -1, "1969-12-31 23:59:59 UTC"},
		{"known value", 1700000000, "2023-11-14 22:13:20 UTC"},
		{"fractional seconds truncate", 100.7, "1970-01-01 00:01:40 UTC"},
		{"negative fractional (ms truncation)", -0.5, "1969-12-31 23:59:59 UTC"},
		{"NaN falls back to numeric string", math.NaN(), "NaN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatTimestamp(tt.in); got != tt.want {
				t.Errorf("FormatTimestamp(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestFormatNumber(t *testing.T) {
	tests := []struct {
		in   int
		want string
	}{
		{0, "0"},
		{7, "7"},
		{999, "999"},
		{1000, "1,000"},
		{12345, "12,345"},
		{999999, "999,999"},
		{1000000, "1,000,000"},
		{1234567, "1,234,567"},
		{-1, "-1"},
		{-999, "-999"},
		{-1234, "-1,234"},
		{-1000000, "-1,000,000"},
	}
	for _, tt := range tests {
		if got := FormatNumber(tt.in); got != tt.want {
			t.Errorf("FormatNumber(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestFormatPercent(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{0.985, "98.5"},
		{1, "100.0"},
		{0, "0.0"},
		{0.5, "50.0"},
		{0.333, "33.3"},
		{0.8, "80.0"},
	}
	for _, tt := range tests {
		if got := FormatPercent(tt.in); got != tt.want {
			t.Errorf("FormatPercent(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestFormatLocaleDateTime(t *testing.T) {
	tests := []struct {
		name string
		in   float64
		want string
	}{
		{"evening", 1700000000, "11/14/2023, 10:13:20 PM"},
		{"epoch zero is 12 AM", 0, "1/1/1970, 12:00:00 AM"},
		{"single-digit month/day/hour unpadded", 978310923, "1/1/2001, 1:02:03 AM"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatLocaleDateTime(tt.in); got != tt.want {
				t.Errorf("FormatLocaleDateTime(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestTruncateContent(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"short", "hello", "hello"},
		{"exactly 300 unchanged", strings.Repeat("x", 300), strings.Repeat("x", 300)},
		{"301 truncates to 297 + ellipsis", strings.Repeat("x", 301), strings.Repeat("x", 297) + "..."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TruncateContent(tt.in); got != tt.want {
				t.Errorf("TruncateContent: got %q (len %d), want %q", got, len(got), tt.want)
			}
		})
	}
	t.Run("truncated result is exactly 300 runes", func(t *testing.T) {
		got := TruncateContent(strings.Repeat("x", 500))
		if n := utf8.RuneCountInString(got); n != 300 {
			t.Errorf("rune count = %d, want 300", n)
		}
	})
	t.Run("rune-safe with astral-plane emoji", func(t *testing.T) {
		in := strings.Repeat("\U0001F600", 301) // 301 runes, 602 UTF-16 units
		got := TruncateContent(in)
		want := strings.Repeat("\U0001F600", 297) + "..."
		if got != want {
			t.Errorf("emoji truncation mismatch (got %d runes)", utf8.RuneCountInString(got))
		}
		if !utf8.ValidString(got) {
			t.Error("result is not valid UTF-8")
		}
	})
	t.Run("exactly 300 emoji unchanged", func(t *testing.T) {
		in := strings.Repeat("\U0001F600", 300)
		if got := TruncateContent(in); got != in {
			t.Error("300-rune emoji string must not be truncated")
		}
	})
}

func TestTruncateCommentBody(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"short", "hi", "hi"},
		{"exactly 300 unchanged", strings.Repeat("y", 300), strings.Repeat("y", 300)},
		{"301 truncates to 300 + ellipsis", strings.Repeat("y", 301), strings.Repeat("y", 300) + "..."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TruncateCommentBody(tt.in); got != tt.want {
				t.Errorf("TruncateCommentBody: got len %d, want len %d", len(got), len(tt.want))
			}
		})
	}
	t.Run("truncated result is exactly 303 runes", func(t *testing.T) {
		got := TruncateCommentBody(strings.Repeat("y", 500))
		if n := utf8.RuneCountInString(got); n != 303 {
			t.Errorf("rune count = %d, want 303", n)
		}
	})
	t.Run("rune-safe with astral-plane emoji", func(t *testing.T) {
		in := strings.Repeat("\U0001F680", 301)
		want := strings.Repeat("\U0001F680", 300) + "..."
		if got := TruncateCommentBody(in); got != want {
			t.Errorf("emoji truncation mismatch (got %d runes)", utf8.RuneCountInString(got))
		}
	})
}

func TestJoinInsights(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want string
	}{
		{"nil", nil, ""},
		{"empty", []string{}, ""},
		{"single", []string{"a"}, "a"},
		{"two use separator", []string{"a", "b"}, "a\n  - b"},
		{"three", []string{"a", "b", "c"}, "a\n  - b\n  - c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := JoinInsights(tt.in); got != tt.want {
				t.Errorf("JoinInsights(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRenderBulletList(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want string
	}{
		// decisions §12: NO dangling "- " bullet for empty lists.
		{"nil renders empty", nil, ""},
		{"empty renders empty", []string{}, ""},
		{"single", []string{"a"}, "- a"},
		{"two flat bullets", []string{"a", "b"}, "- a\n- b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RenderBulletList(tt.in); got != tt.want {
				t.Errorf("RenderBulletList(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Heuristics
// ---------------------------------------------------------------------------

func TestAnalyzeUserActivity(t *testing.T) {
	const (
		commenter = "Primarily a commenter, highly engaged in discussions"
		creator   = "Content creator, focuses on sharing posts"
		balanced  = "Balanced participation in both posting and commenting"
		newUser   = "New user, still exploring Reddit"
		longTime  = "Long-time Redditor with extensive platform experience"
		leader    = "Community leader who helps maintain subreddit quality"
	)
	tests := []struct {
		name  string
		ratio float64
		isMod bool
		age   float64
		want  []string
	}{
		{"ratio just above 5", 5.000001, false, 100, []string{commenter}},
		{"ratio exactly 5 is balanced (strict >)", 5, false, 100, []string{balanced}},
		{"ratio exactly 0.2 is balanced (strict <)", 0.2, false, 100, []string{balanced}},
		{"ratio just below 0.2", 0.19, false, 100, []string{creator}},
		{"negative ratio is creator", -0.1, false, 100, []string{creator}},
		{"age below 30 adds new user", 1, false, 29.999, []string{balanced, newUser}},
		{"age exactly 30 has no age insight", 1, false, 30, []string{balanced}},
		{"age exactly 1825 has no age insight", 1, false, 1825, []string{balanced}},
		{"age above 1825 adds long-time", 1, false, 1825.5, []string{balanced, longTime}},
		{"mod appended last", 6, true, 10, []string{commenter, newUser, leader}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AnalyzeUserActivity(tt.ratio, tt.isMod, tt.age)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAnalyzePostEngagement(t *testing.T) {
	const (
		highlySuccessful = "Highly successful post with strong community approval"
		wellReceived     = "Well-received post with good engagement"
		controversial    = "Controversial post that sparked debate"
		significant      = "Generated significant discussion"
		discussable      = "Highly discussable content with active comment section"
		yetToReceive     = "Yet to receive community interaction"
	)
	tests := []struct {
		name     string
		score    int
		ratio    float64
		comments int
		want     []string
	}{
		{"score 1000 fails strict > 1000", 1000, 0.96, 0, []string{wellReceived, yetToReceive}},
		{"ratio 0.95 fails strict > 0.95", 1001, 0.95, 0, []string{wellReceived, yetToReceive}},
		{"score 1001 ratio 0.96 highly successful", 1001, 0.96, 0, []string{highlySuccessful, yetToReceive}},
		{"score 100 fails strict > 100", 100, 0.96, 0, []string{yetToReceive}},
		{"ratio 0.8 fails strict > 0.8, then ratio not < 0.5", 101, 0.8, 0, []string{yetToReceive}},
		{"ratio 0.5 fails strict < 0.5", 50, 0.5, 0, []string{yetToReceive}},
		{"ratio just below 0.5 controversial", 50, 0.49, 10, []string{controversial}},
		{"comments 101 significant", 300, 0.7, 101, []string{significant}},
		{"comments 100 fails strict > 100 and not > score*0.5", 300, 0.7, 100, nil},
		{"comments just above score*0.5", 10, 0.7, 6, []string{discussable}},
		{"comments exactly score*0.5 no label", 10, 0.7, 5, nil},
		{"negative score float math (5 > -5)", -10, 0.7, 5, []string{discussable}},
		{"negative score with low ratio", -10, 0.4, 5, []string{controversial, discussable}},
		{"can be empty", 50, 0.7, 10, nil},
		{"both chains fire in order", 1001, 0.96, 101, []string{highlySuccessful, significant}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AnalyzePostEngagement(tt.score, tt.ratio, tt.comments)
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAnalyzeSubredditHealth(t *testing.T) {
	const (
		major       = "Major subreddit with massive following"
		established = "Well-established community"
		niche       = "Niche community, potential for growth"
		active      = "Highly active community with strong engagement"
		couldGrow   = "Could benefit from more community engagement initiatives"
		mature      = "Mature subreddit with established culture"
		newSub      = "New subreddit still forming its community"
	)
	tests := []struct {
		name        string
		subscribers int
		activeUsers *int
		ageDays     float64
		want        []string
	}{
		{"above 1M major", 1000001, nil, 500, []string{major}},
		{"exactly 1M is well-established (strict >)", 1000000, nil, 500, []string{established}},
		{"above 100k established", 100001, nil, 500, []string{established}},
		{"exactly 100k no size label", 100000, nil, 500, nil},
		{"exactly 1000 no size label", 1000, nil, 500, nil},
		{"below 1000 niche", 999, nil, 500, []string{niche}},
		{"nil active users skips activity group", 50000, nil, 500, nil},
		{"ratio just above 0.1 highly active", 1000, intPtr(101), 500, []string{active}},
		{"ratio exactly 0.1 no activity label", 1000, intPtr(100), 500, nil},
		{"ratio exactly 0.01 no activity label", 1000, intPtr(10), 500, nil},
		{"ratio below 0.01 could grow", 1000, intPtr(9), 500, []string{couldGrow}},
		// decisions §11: division-by-zero guard skips ratio labels entirely.
		{"zero subscribers skips ratio labels", 0, intPtr(5), 500, []string{niche}},
		{"age above 1825 mature", 50000, nil, 1826, []string{mature}},
		{"age exactly 1825 no age label", 50000, nil, 1825, nil},
		{"age exactly 90 no age label", 50000, nil, 90, nil},
		{"age below 90 new", 50000, nil, 89, []string{newSub}},
		{"all three groups in order", 2000000, intPtr(300000), 3000, []string{major, active, mature}},
		{"can be empty", 50000, intPtr(2500), 500, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AnalyzeSubredditHealth(tt.subscribers, tt.activeUsers, tt.ageDays)
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetUserRecommendations(t *testing.T) {
	const (
		morePosts  = "Consider creating more posts to share your expertise"
		engageMore = "Engage more in discussions to build community connections"
		explore    = "Explore popular subreddits in your areas of interest"
		guidelines = "Read community guidelines before posting"
		modShare   = "Share moderation insights with other community leaders"
	)
	tests := []struct {
		name  string
		ratio float64
		isMod bool
		age   float64
		want  []string
	}{
		{"nothing matched yields fallback", 1, false, 100, []string{FallbackRecommendation}},
		{"ratio exactly 5 no karma rec (strict)", 5, false, 100, []string{FallbackRecommendation}},
		{"ratio exactly 0.2 no karma rec (strict)", 0.2, false, 100, []string{FallbackRecommendation}},
		{"high ratio", 6, false, 100, []string{morePosts}},
		{"low ratio", 0.1, false, 100, []string{engageMore}},
		{"new account adds two in order", 1, false, 29, []string{explore, guidelines}},
		{"age exactly 30 no new-account recs", 1, false, 30, []string{FallbackRecommendation}},
		{"mod only", 1, true, 100, []string{modShare}},
		{"all branches in order", 0.1, true, 10, []string{engageMore, explore, guidelines, modShare}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GetUserRecommendations(tt.ratio, tt.isMod, tt.age)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetBestEngagementTime(t *testing.T) {
	const (
		peak     = "Posted during peak engagement hours (2 PM - 6 PM), good timing!"
		offPeak  = "Consider posting during more active hours (morning to evening)"
		moderate = "Posted during moderate activity hours, timing could be optimized"
	)
	// Build timestamps whose server-LOCAL hour is known, so the test is
	// timezone-independent (GetBestEngagementTime uses time.Local by design).
	localEpoch := func(hour int) float64 {
		return float64(time.Date(2024, 6, 15, hour, 30, 0, 0, time.Local).Unix())
	}
	tests := []struct {
		hour int
		want string
	}{
		{14, peak},
		{16, peak},
		{18, peak},
		{13, moderate},
		{19, moderate},
		{22, moderate},
		{6, moderate},
		{23, offPeak},
		{0, offPeak},
		{5, offPeak},
	}
	for _, tt := range tests {
		if got := GetBestEngagementTime(localEpoch(tt.hour)); got != tt.want {
			t.Errorf("hour %d: got %q, want %q", tt.hour, got, tt.want)
		}
	}
}

func TestGetSubredditEngagementTips(t *testing.T) {
	const (
		peakHours  = "Post during peak hours for maximum visibility"
		polished   = "Ensure content is highly polished due to high competition"
		engageGrow = "Engage actively to help grow the community"
		crossPost  = "Consider cross-posting to related larger subreddits"
		quick      = "Quick responses recommended due to high activity"
	)
	tests := []struct {
		name string
		sub  reddit.Subreddit
		want []string
	}{
		{"above 1M two tips", reddit.Subreddit{Subscribers: 1000001}, []string{peakHours, polished}},
		{"exactly 1M no size tips (strict) -> fallback", reddit.Subreddit{Subscribers: 1000000}, []string{FallbackEngagementTip}},
		{"below 1000 two tips", reddit.Subreddit{Subscribers: 999}, []string{engageGrow, crossPost}},
		{"exactly 1000 no size tips -> fallback", reddit.Subreddit{Subscribers: 1000}, []string{FallbackEngagementTip}},
		{"mid size no active -> fallback", reddit.Subreddit{Subscribers: 50000}, []string{FallbackEngagementTip}},
		{
			"activity ratio just above 0.1",
			reddit.Subreddit{Subscribers: 1000, ActiveUserCount: intPtr(101)},
			[]string{quick},
		},
		{
			"activity ratio exactly 0.1 no tip -> fallback",
			reddit.Subreddit{Subscribers: 1000, ActiveUserCount: intPtr(100)},
			[]string{FallbackEngagementTip},
		},
		{
			"size tips then activity tip in order",
			reddit.Subreddit{Subscribers: 2000000, ActiveUserCount: intPtr(300000)},
			[]string{peakHours, polished, quick},
		},
		// decisions §11: Subscribers == 0 skips the ratio tip (no +Inf).
		{
			"zero subscribers skips ratio tip",
			reddit.Subreddit{Subscribers: 0, ActiveUserCount: intPtr(5)},
			[]string{engageGrow, crossPost},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GetSubredditEngagementTips(tt.sub)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAnalyzeCommentImpact(t *testing.T) {
	const (
		upvoted       = "Highly upvoted comment with significant community agreement"
		controversial = "Controversial or contested viewpoint"
		refined       = "Refined for clarity or accuracy"
		opContext     = "Author's perspective adds context to original post"
	)
	tests := []struct {
		name     string
		score    int
		isEdited bool
		isOP     bool
		want     []string
	}{
		{"nothing matched yields fallback", 50, false, false, []string{FallbackCommentAnalysis}},
		{"score exactly 100 no label (strict)", 100, false, false, []string{FallbackCommentAnalysis}},
		{"score 101 highly upvoted", 101, false, false, []string{upvoted}},
		{"score exactly 0 no label (strict <)", 0, false, false, []string{FallbackCommentAnalysis}},
		{"negative score controversial", -1, false, false, []string{controversial}},
		{"edited and OP in order", 0, true, true, []string{refined, opContext}},
		{"all in order", 150, true, true, []string{upvoted, refined, opContext}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AnalyzeCommentImpact(tt.score, tt.isEdited, tt.isOP)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Formatter entry points
// ---------------------------------------------------------------------------

func TestFormatUserInfo(t *testing.T) {
	pinNow(t)

	t.Run("linkKarma zero uses divisor 1", func(t *testing.T) {
		got := FormatUserInfo(reddit.User{
			Name:         "spez",
			CommentKarma: 100,
			LinkKarma:    0, // ratio = 100/1 = 100 > 5
			TotalKarma:   100,
			CreatedUTC:   0, // age ≈ 19676 days > 1825
			ProfileURL:   "https://reddit.com/user/spez",
		})
		want := UserInfo{
			Username:       "spez",
			CommentKarma:   100,
			PostKarma:      0,
			TotalKarma:     100,
			AccountStatus:  []string{"Regular User"},
			AccountCreated: "1970-01-01 00:00:00 UTC",
			ProfileURL:     "https://reddit.com/user/spez",
			ActivityAnalysis: []string{
				"Primarily a commenter, highly engaged in discussions",
				"Long-time Redditor with extensive platform experience",
			},
			Recommendations: []string{"Consider creating more posts to share your expertise"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v\nwant %+v", got, want)
		}
	})

	t.Run("negative linkKarma used as-is", func(t *testing.T) {
		got := FormatUserInfo(reddit.User{
			Name:         "neg",
			CommentKarma: 1,
			LinkKarma:    -10, // ratio = -0.1 < 0.2 → content creator
			CreatedUTC:   float64(fixedNowEpoch) - 86400*100,
		})
		if got.ActivityAnalysis[0] != "Content creator, focuses on sharing posts" {
			t.Errorf("activity = %v, want content-creator branch", got.ActivityAnalysis)
		}
		if !reflect.DeepEqual(got.Recommendations,
			[]string{"Engage more in discussions to build community connections"}) {
			t.Errorf("recommendations = %v", got.Recommendations)
		}
	})

	t.Run("account status order and mod insights", func(t *testing.T) {
		got := FormatUserInfo(reddit.User{
			Name:         "mod",
			CommentKarma: 10,
			LinkKarma:    10, // ratio 1 → balanced
			IsMod:        true,
			IsGold:       true,
			IsEmployee:   true,
			CreatedUTC:   float64(fixedNowEpoch) - 86400*100, // 100 days, no age insight
		})
		if !reflect.DeepEqual(got.AccountStatus,
			[]string{"Moderator", "Reddit Gold Member", "Reddit Employee"}) {
			t.Errorf("AccountStatus = %v", got.AccountStatus)
		}
		wantActivity := []string{
			"Balanced participation in both posting and commenting",
			"Community leader who helps maintain subreddit quality",
		}
		if !reflect.DeepEqual(got.ActivityAnalysis, wantActivity) {
			t.Errorf("ActivityAnalysis = %v, want %v", got.ActivityAnalysis, wantActivity)
		}
		if !reflect.DeepEqual(got.Recommendations,
			[]string{"Share moderation insights with other community leaders"}) {
			t.Errorf("Recommendations = %v", got.Recommendations)
		}
	})

	t.Run("new account gets two recommendations", func(t *testing.T) {
		got := FormatUserInfo(reddit.User{
			Name:         "newbie",
			CommentKarma: 10,
			LinkKarma:    10,
			CreatedUTC:   float64(fixedNowEpoch) - 86400*5, // 5 days old
		})
		want := []string{
			"Explore popular subreddits in your areas of interest",
			"Read community guidelines before posting",
		}
		if !reflect.DeepEqual(got.Recommendations, want) {
			t.Errorf("Recommendations = %v, want %v", got.Recommendations, want)
		}
	})
}

func TestFormatPostInfo(t *testing.T) {
	flair := "Discussion"
	t.Run("self post with all flags", func(t *testing.T) {
		post := reddit.Post{
			ID:            "abc123",
			Title:         "Hello",
			Author:        "alice",
			Subreddit:     "test",
			Selftext:      "body text",
			URL:           "https://example.com/ignored-for-self",
			Score:         1500,
			UpvoteRatio:   0.97,
			NumComments:   200,
			CreatedUTC:    0,
			Over18:        true,
			Spoiler:       true,
			Edited:        true,
			IsSelf:        true,
			LinkFlairText: &flair,
			Permalink:     "/r/test/comments/abc123/hello/",
		}
		got := FormatPostInfo(post)
		if got.Type != "Text Post" {
			t.Errorf("Type = %q", got.Type)
		}
		if got.Content != "body text" {
			t.Errorf("Content = %q (self posts use Selftext)", got.Content)
		}
		if !reflect.DeepEqual(got.Metadata.Flags, []string{"NSFW", "Spoiler", "Edited"}) {
			t.Errorf("Flags = %v", got.Metadata.Flags)
		}
		if got.Metadata.Flair != "Discussion" {
			t.Errorf("Flair = %q", got.Metadata.Flair)
		}
		if got.Metadata.Posted != "1970-01-01 00:00:00 UTC" {
			t.Errorf("Posted = %q", got.Metadata.Posted)
		}
		if got.Links.FullPost != "https://reddit.com/r/test/comments/abc123/hello/" {
			t.Errorf("FullPost = %q", got.Links.FullPost)
		}
		if got.Links.ShortLink != "https://redd.it/abc123" {
			t.Errorf("ShortLink = %q", got.Links.ShortLink)
		}
		wantAnalysis := []string{
			"Highly successful post with strong community approval",
			"Generated significant discussion",
		}
		if !reflect.DeepEqual(got.EngagementAnalysis, wantAnalysis) {
			t.Errorf("EngagementAnalysis = %v", got.EngagementAnalysis)
		}
		if want := GetBestEngagementTime(0); got.BestTimeToEngage != want {
			t.Errorf("BestTimeToEngage = %q, want %q", got.BestTimeToEngage, want)
		}
		if got.Stats != (PostStats{Score: 1500, UpvoteRatio: 0.97, Comments: 200}) {
			t.Errorf("Stats = %+v", got.Stats)
		}
	})

	t.Run("link post, no flags, nil flair", func(t *testing.T) {
		got := FormatPostInfo(reddit.Post{
			ID:        "xyz",
			URL:       "https://example.com",
			IsSelf:    false,
			Permalink: "/r/test/comments/xyz/t/",
		})
		if got.Type != "Link Post" {
			t.Errorf("Type = %q", got.Type)
		}
		if got.Content != "https://example.com" {
			t.Errorf("Content = %q (link posts use URL)", got.Content)
		}
		if len(got.Metadata.Flags) != 0 {
			t.Errorf("Flags = %v, want empty", got.Metadata.Flags)
		}
		if got.Metadata.Flair != "None" {
			t.Errorf("Flair = %q, want \"None\"", got.Metadata.Flair)
		}
	})

	t.Run("content truncated at 297 runes", func(t *testing.T) {
		got := FormatPostInfo(reddit.Post{
			IsSelf:   true,
			Selftext: strings.Repeat("a", 400),
		})
		if want := strings.Repeat("a", 297) + "..."; got.Content != want {
			t.Errorf("Content len = %d, want 300", len(got.Content))
		}
	})

	t.Run("engagement analysis may be empty", func(t *testing.T) {
		got := FormatPostInfo(reddit.Post{Score: 50, UpvoteRatio: 0.7, NumComments: 10})
		if len(got.EngagementAnalysis) != 0 {
			t.Errorf("EngagementAnalysis = %v, want empty", got.EngagementAnalysis)
		}
		if RenderBulletList(got.EngagementAnalysis) != "" {
			t.Error("empty analysis must render without a dangling bullet (decisions §12)")
		}
	})
}

func TestFormatSubredditInfo(t *testing.T) {
	pinNow(t)

	t.Run("full derivation", func(t *testing.T) {
		active := 1200
		sub := reddit.Subreddit{
			DisplayName:       "golang",
			Title:             "The Go Programming Language",
			Description:       strings.Repeat("d", 301),
			PublicDescription: strings.Repeat("p", 400), // NEVER truncated
			Subscribers:       250000,
			ActiveUserCount:   &active,
			CreatedUTC:        0, // age ≈ 19676 days
			Over18:            false,
			SubredditType:     "public",
			URL:               "/r/golang/",
		}
		got := FormatSubredditInfo(sub)
		if got.Name != "golang" || got.Title != "The Go Programming Language" {
			t.Errorf("Name/Title = %q/%q", got.Name, got.Title)
		}
		if !reflect.DeepEqual(got.Metadata.Flags, []string{"Type: public"}) {
			t.Errorf("Flags = %v", got.Metadata.Flags)
		}
		if got.Metadata.Created != "1970-01-01 00:00:00 UTC" {
			t.Errorf("Created = %q", got.Metadata.Created)
		}
		if got.Description.Short != strings.Repeat("p", 400) {
			t.Error("Description.Short must never be truncated")
		}
		if want := strings.Repeat("d", 297) + "..."; got.Description.Full != want {
			t.Errorf("Description.Full len = %d, want 300", len(got.Description.Full))
		}
		if got.Links.Subreddit != "https://reddit.com/r/golang/" {
			t.Errorf("Links.Subreddit = %q", got.Links.Subreddit)
		}
		if got.Links.Wiki != "https://reddit.com/r/golang/wiki" {
			t.Errorf("Links.Wiki = %q", got.Links.Wiki)
		}
		if got.Stats.Subscribers != 250000 || got.Stats.ActiveUsers == nil || *got.Stats.ActiveUsers != 1200 {
			t.Errorf("Stats = %+v", got.Stats)
		}
		// 250000 subs → well-established; 1200/250000 = 0.0048 < 0.01; age > 1825.
		wantAnalysis := []string{
			"Well-established community",
			"Could benefit from more community engagement initiatives",
			"Mature subreddit with established culture",
		}
		if !reflect.DeepEqual(got.CommunityAnalysis, wantAnalysis) {
			t.Errorf("CommunityAnalysis = %v", got.CommunityAnalysis)
		}
		if !reflect.DeepEqual(got.EngagementTips, []string{FallbackEngagementTip}) {
			t.Errorf("EngagementTips = %v", got.EngagementTips)
		}
	})

	t.Run("NSFW flag ordering and None fallback", func(t *testing.T) {
		got := FormatSubredditInfo(reddit.Subreddit{
			Over18:        true,
			SubredditType: "restricted",
			CreatedUTC:    float64(fixedNowEpoch),
		})
		if !reflect.DeepEqual(got.Metadata.Flags, []string{"NSFW", "Type: restricted"}) {
			t.Errorf("Flags = %v", got.Metadata.Flags)
		}

		got = FormatSubredditInfo(reddit.Subreddit{CreatedUTC: float64(fixedNowEpoch)})
		if !reflect.DeepEqual(got.Metadata.Flags, []string{"None"}) {
			t.Errorf("empty flags = %v, want [None]", got.Metadata.Flags)
		}
	})

	t.Run("nil active users stays nil", func(t *testing.T) {
		got := FormatSubredditInfo(reddit.Subreddit{
			Subscribers: 5000,
			CreatedUTC:  float64(fixedNowEpoch) - 86400*500,
		})
		if got.Stats.ActiveUsers != nil {
			t.Errorf("ActiveUsers = %v, want nil", got.Stats.ActiveUsers)
		}
		if len(got.CommunityAnalysis) != 0 {
			t.Errorf("CommunityAnalysis = %v, want empty", got.CommunityAnalysis)
		}
	})
}

func TestFormatCommentInfo(t *testing.T) {
	t.Run("flags in order", func(t *testing.T) {
		got := FormatCommentInfo(reddit.Comment{
			Author:          "bob",
			Body:            "a comment",
			Score:           150,
			Subreddit:       "test",
			SubmissionTitle: "Thread title",
			CreatedUTC:      0,
			Edited:          true,
			IsSubmitter:     true,
			Permalink:       "/r/test/comments/abc/x/def/",
		})
		if !reflect.DeepEqual(got.Flags, []string{"Edited", "OP"}) {
			t.Errorf("Flags = %v", got.Flags)
		}
		if got.Link != "https://reddit.com/r/test/comments/abc/x/def/" {
			t.Errorf("Link = %q", got.Link)
		}
		if got.Context != (CommentContext{Subreddit: "test", Thread: "Thread title"}) {
			t.Errorf("Context = %+v", got.Context)
		}
		if got.Metadata.Posted != "1970-01-01 00:00:00 UTC" {
			t.Errorf("Posted = %q", got.Metadata.Posted)
		}
		want := []string{
			"Highly upvoted comment with significant community agreement",
			"Refined for clarity or accuracy",
			"Author's perspective adds context to original post",
		}
		if !reflect.DeepEqual(got.CommentAnalysis, want) {
			t.Errorf("CommentAnalysis = %v", got.CommentAnalysis)
		}
	})

	t.Run("no flags falls back to None and analysis fallback", func(t *testing.T) {
		got := FormatCommentInfo(reddit.Comment{Body: "x", Score: 1})
		if !reflect.DeepEqual(got.Flags, []string{"None"}) {
			t.Errorf("Flags = %v, want [None]", got.Flags)
		}
		if !reflect.DeepEqual(got.CommentAnalysis, []string{FallbackCommentAnalysis}) {
			t.Errorf("CommentAnalysis = %v", got.CommentAnalysis)
		}
	})

	t.Run("body truncated per formatter rule (297)", func(t *testing.T) {
		got := FormatCommentInfo(reddit.Comment{Body: strings.Repeat("b", 301)})
		if want := strings.Repeat("b", 297) + "..."; got.Content != want {
			t.Errorf("Content len = %d, want 300", len(got.Content))
		}
	})
}

func TestFormatPost(t *testing.T) {
	t.Run("integer percent rounds half up", func(t *testing.T) {
		// 0.875 is exactly representable; 87.5 rounds to 88.
		got := FormatPost(reddit.Post{UpvoteRatio: 0.875})
		if got.UpvoteRatio != 88 {
			t.Errorf("UpvoteRatio = %d, want 88", got.UpvoteRatio)
		}
		if FormatPost(reddit.Post{UpvoteRatio: 0.5}).UpvoteRatio != 50 {
			t.Error("0.5 should round to 50")
		}
		if FormatPost(reddit.Post{UpvoteRatio: 1}).UpvoteRatio != 100 {
			t.Error("1.0 should round to 100")
		}
	})

	t.Run("passthrough fields", func(t *testing.T) {
		got := FormatPost(reddit.Post{
			Title:       "T",
			Author:      "a",
			Subreddit:   "s",
			Score:       42,
			UpvoteRatio: 0.9,
			NumComments: 7,
			CreatedUTC:  0,
			Selftext:    strings.Repeat("z", 500), // untruncated
			Permalink:   "/r/s/comments/id/t/",
			Over18:      true,
			Spoiler:     true,
		})
		want := SimplePost{
			Title:       "T",
			Author:      "a",
			Subreddit:   "s",
			Score:       42,
			UpvoteRatio: 90,
			NumComments: 7,
			CreatedAt:   "1970-01-01 00:00:00 UTC",
			Selftext:    strings.Repeat("z", 500),
			Permalink:   "/r/s/comments/id/t/",
			NSFW:        true,
			Spoiler:     true,
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v\nwant %+v", got, want)
		}
	})
}
