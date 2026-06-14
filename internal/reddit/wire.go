package reddit

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// decodeBody decodes an HTTP response body as JSON into v, always closing
// the body.
func decodeBody(resp *http.Response, v any) error {
	defer resp.Body.Close()
	return decodeInto(resp.Body, v)
}

// decodeInto decodes JSON from r into v.
func decodeInto(r io.Reader, v any) error {
	return json.NewDecoder(r).Decode(v)
}

// unmarshalRaw decodes a raw JSON fragment into v.
func unmarshalRaw(raw json.RawMessage, v any) error {
	return json.Unmarshal(raw, v)
}

// Wire-format types and parsing helpers for Reddit's JSON API
// (.spec/client.md §4). All types here are unexported implementation detail.

// wireListing is the standard Reddit listing envelope:
// { "kind": "Listing", "data": { "children": [ {kind, data}, ... ] } }.
type wireListing struct {
	Data struct {
		Children []wireChild `json:"children"`
	} `json:"data"`
}

// wireChild is one listing child; Data is left raw so callers can decode it
// per kind (t1 comment, t2 user, t3 post, t5 subreddit, "more" stubs...).
type wireChild struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

// wireEdited models Reddit's `edited` field, which is either the boolean
// false or an epoch float. Coercion is: false → false, any non-zero number →
// true (.spec/client.md §4 parsePostData).
type wireEdited bool

func (e *wireEdited) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch t := v.(type) {
	case bool:
		*e = wireEdited(t)
	case float64:
		*e = wireEdited(t != 0)
	default:
		*e = false
	}
	return nil
}

// wirePost is the t3 (link/self post) wire shape used by parsePostData.
type wirePost struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Author        string     `json:"author"`
	Subreddit     string     `json:"subreddit"`
	Selftext      string     `json:"selftext"`
	URL           string     `json:"url"`
	Score         int        `json:"score"`
	UpvoteRatio   float64    `json:"upvote_ratio"`
	NumComments   int        `json:"num_comments"`
	CreatedUTC    float64    `json:"created_utc"`
	Over18        bool       `json:"over_18"`
	Spoiler       bool       `json:"spoiler"`
	Edited        wireEdited `json:"edited"`
	IsSelf        bool       `json:"is_self"`
	LinkFlairText *string    `json:"link_flair_text"`
	Permalink     string     `json:"permalink"`
}

// parsePostData maps a raw t3 wire payload to the domain Post
// (.spec/client.md §4 parsePostData table).
func parsePostData(raw json.RawMessage) (Post, error) {
	var w wirePost
	if err := json.Unmarshal(raw, &w); err != nil {
		return Post{}, err
	}
	return Post{
		ID:            w.ID,
		Title:         w.Title,
		Author:        w.Author,
		Subreddit:     w.Subreddit,
		Selftext:      w.Selftext,
		URL:           w.URL,
		Score:         w.Score,
		UpvoteRatio:   w.UpvoteRatio,
		NumComments:   w.NumComments,
		CreatedUTC:    w.CreatedUTC,
		Over18:        w.Over18,
		Spoiler:       w.Spoiler,
		Edited:        bool(w.Edited),
		IsSelf:        w.IsSelf,
		LinkFlairText: w.LinkFlairText,
		Permalink:     w.Permalink,
	}, nil
}

// wireSubredditResult is the t5 (subreddit) wire shape, used by
// GetSubredditInfo (/about.json) and by SearchReddit type=sr results
// (decisions §4).
type wireSubredditResult struct {
	ID                string  `json:"id"`
	DisplayName       string  `json:"display_name"`
	Title             string  `json:"title"`
	Description       string  `json:"description"`
	PublicDescription string  `json:"public_description"`
	Subscribers       int     `json:"subscribers"`
	ActiveUserCount   *int    `json:"active_user_count"`
	CreatedUTC        float64 `json:"created_utc"`
	Over18            bool    `json:"over18"`
	SubredditType     string  `json:"subreddit_type"`
	URL               string  `json:"url"`
}

// wireUser is the t2 (account) wire shape, used by GetUser (/about.json) and
// by SearchReddit type=user results (decisions §4).
type wireUser struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	CommentKarma int     `json:"comment_karma"`
	LinkKarma    int     `json:"link_karma"`
	TotalKarma   *int    `json:"total_karma"`
	IsMod        bool    `json:"is_mod"`
	IsGold       bool    `json:"is_gold"`
	IsEmployee   bool    `json:"is_employee"`
	CreatedUTC   float64 `json:"created_utc"`
}

// totalKarma returns total_karma when present, otherwise comment_karma + link_karma.
func (w wireUser) totalKarma() int {
	if w.TotalKarma != nil {
		return *w.TotalKarma
	}
	return w.CommentKarma + w.LinkKarma
}

// wireComment is the t1 wire shape used by the comment-tree walk and the
// user-comments listing. Body stays raw so an ABSENT body (the "more"-stub
// skip condition) can be distinguished from a present-but-null one.
type wireComment struct {
	ID               string          `json:"id"`
	Author           string          `json:"author"`
	Body             json.RawMessage `json:"body"`
	Score            int             `json:"score"`
	Controversiality int             `json:"controversiality"`
	Subreddit        string          `json:"subreddit"`
	LinkTitle        *string         `json:"link_title"`
	CreatedUTC       float64         `json:"created_utc"`
	Edited           wireEdited      `json:"edited"`
	IsSubmitter      bool            `json:"is_submitter"`
	Permalink        string          `json:"permalink"`
	ParentID         string          `json:"parent_id"`
	Replies          json.RawMessage `json:"replies"`
}

// bodyString decodes a raw comment body. present is false only when the
// field was absent from the JSON; a JSON null or non-string value is
// "present" and maps to "".
func bodyString(raw json.RawMessage) (body string, present bool) {
	if raw == nil {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", true
	}
	return s, true
}

// isJSONObject reports whether raw's first non-whitespace byte opens a JSON
// object. Used for the `replies`-is-""-or-listing branch: recurse only into
// non-string listing objects (.spec/client.md §4 getPostComments).
func isJSONObject(raw json.RawMessage) bool {
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		default:
			return b == '{'
		}
	}
	return false
}

// flattenCommentTree walks listing children depth-first PRE-ORDER, appending
// to out. Skips kind != "t1" (drops "more" stubs without expansion) and
// comments with an absent body. submissionTitle is the parent post's title,
// stamped on every comment. Children are flattened immediately after their
// parent at depth+1.
func flattenCommentTree(children []wireChild, depth int, submissionTitle string, out []Comment) ([]Comment, error) {
	for _, ch := range children {
		if ch.Kind != "t1" {
			continue
		}
		var wc wireComment
		if err := json.Unmarshal(ch.Data, &wc); err != nil {
			return out, err
		}
		body, present := bodyString(wc.Body)
		if !present {
			continue
		}
		out = append(out, Comment{
			ID:               wc.ID,
			Author:           wc.Author,
			Body:             body,
			Score:            wc.Score,
			Controversiality: wc.Controversiality,
			Subreddit:        wc.Subreddit,
			SubmissionTitle:  submissionTitle,
			CreatedUTC:       wc.CreatedUTC,
			Edited:           bool(wc.Edited),
			IsSubmitter:      wc.IsSubmitter,
			Permalink:        wc.Permalink,
			Depth:            depth,
			ParentID:         wc.ParentID,
		})
		if isJSONObject(wc.Replies) {
			var nested wireListing
			if err := json.Unmarshal(wc.Replies, &nested); err != nil {
				return out, err
			}
			var err error
			out, err = flattenCommentTree(nested.Data.Children, depth+1, submissionTitle, out)
			if err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// apiEnvelope is the `{ json: { errors, data } }` envelope returned by the
// api_type=json write endpoints (/api/submit, /api/comment,
// /api/editusertext). Errors tuples are [code, message, field?]; only the
// message (index 1) is surfaced (.spec/client.md §4).
type apiEnvelope struct {
	JSON struct {
		Errors [][]any `json:"errors"`
		Data   struct {
			ID     string      `json:"id"`
			Name   string      `json:"name"`
			URL    string      `json:"url"`
			Things []wireThing `json:"things"`
		} `json:"data"`
	} `json:"json"`
}

// wireThing is one created thing in a comment-submit response.
type wireThing struct {
	Kind string `json:"kind"`
	Data struct {
		ID        string  `json:"id"`
		Subreddit string  `json:"subreddit"`
		LinkTitle *string `json:"link_title"`
		Permalink string  `json:"permalink"`
	} `json:"data"`
}

// errorMessages extracts the index-1 message of every error tuple. A short
// tuple (fewer than 2 elements) contributes "".
func (e *apiEnvelope) errorMessages() []string {
	msgs := make([]string, 0, len(e.JSON.Errors))
	for _, tuple := range e.JSON.Errors {
		if len(tuple) < 2 {
			msgs = append(msgs, "")
			continue
		}
		if s, ok := tuple[1].(string); ok {
			msgs = append(msgs, s)
		} else {
			msgs = append(msgs, fmt.Sprint(tuple[1]))
		}
	}
	return msgs
}

// redditAPIErrors renders the verbatim "Reddit API errors: …" message from a
// non-empty errors envelope, or nil when there are no errors.
func (e *apiEnvelope) redditAPIErrors() error {
	if len(e.JSON.Errors) == 0 {
		return nil
	}
	return fmt.Errorf("Reddit API errors: %s", strings.Join(e.errorMessages(), ", "))
}

// strPtrOr returns *p when p is non-nil, otherwise fallback, for *string
// wire fields.
func strPtrOr(p *string, fallback string) string {
	if p != nil {
		return *p
	}
	return fallback
}
