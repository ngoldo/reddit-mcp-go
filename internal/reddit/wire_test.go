package reddit

import (
	"encoding/json"
	"testing"
)

func TestParsePostDataEdited(t *testing.T) {
	tests := []struct {
		name   string
		edited string
		want   bool
	}{
		{"false stays false", "false", false},
		{"epoch float coerces to true", "1700000123.0", true},
		{"true stays true", "true", true},
		{"zero is falsy", "0", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := json.RawMessage(`{"id":"x","edited":` + tt.edited + `}`)
			post, err := parsePostData(raw)
			if err != nil {
				t.Fatal(err)
			}
			if post.Edited != tt.want {
				t.Errorf("Edited = %v, want %v", post.Edited, tt.want)
			}
		})
	}
}

func TestParsePostDataLinkFlair(t *testing.T) {
	post, err := parsePostData(json.RawMessage(`{"id":"x","link_flair_text":"Discussion"}`))
	if err != nil {
		t.Fatal(err)
	}
	if post.LinkFlairText == nil || *post.LinkFlairText != "Discussion" {
		t.Errorf("LinkFlairText = %v, want Discussion", post.LinkFlairText)
	}
	post, err = parsePostData(json.RawMessage(`{"id":"x","link_flair_text":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if post.LinkFlairText != nil {
		t.Errorf("LinkFlairText = %v, want nil for wire null", *post.LinkFlairText)
	}
}

func TestBodyString(t *testing.T) {
	tests := []struct {
		name        string
		raw         string // "" means absent field
		wantBody    string
		wantPresent bool
	}{
		{"absent field — the more-stub skip condition", "", "", false},
		{"present string", `"hello"`, "hello", true},
		{"present null maps to empty but is not skipped", "null", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var raw json.RawMessage
			if tt.raw != "" {
				raw = json.RawMessage(tt.raw)
			}
			body, present := bodyString(raw)
			if body != tt.wantBody || present != tt.wantPresent {
				t.Errorf("bodyString(%q) = (%q, %v), want (%q, %v)", tt.raw, body, present, tt.wantBody, tt.wantPresent)
			}
		})
	}
}

func TestIsJSONObject(t *testing.T) {
	tests := []struct {
		raw  string
		want bool
	}{
		{`""`, false},          // replies: "" — no replies
		{`{"data":{}}`, true},  // nested listing
		{` {"a":1}`, true},     // leading whitespace
		{``, false},            // absent
		{`null`, false},        // null
		{`"not empty"`, false}, // any string
	}
	for _, tt := range tests {
		if got := isJSONObject(json.RawMessage(tt.raw)); got != tt.want {
			t.Errorf("isJSONObject(%q) = %v, want %v", tt.raw, got, tt.want)
		}
	}
}

func TestEnvelopeErrorMessages(t *testing.T) {
	var env apiEnvelope
	payload := `{"json":{"errors":[["CODE1","first message","field"],["CODE2","second message"],["SHORT"]],"data":{}}}`
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		t.Fatal(err)
	}
	err := env.redditAPIErrors()
	want := "Reddit API errors: first message, second message, "
	if err == nil || err.Error() != want {
		t.Errorf("redditAPIErrors = %v, want %q", err, want)
	}

	var clean apiEnvelope
	if err := json.Unmarshal([]byte(`{"json":{"errors":[],"data":{}}}`), &clean); err != nil {
		t.Fatal(err)
	}
	if got := clean.redditAPIErrors(); got != nil {
		t.Errorf("empty errors must yield nil, got %v", got)
	}
}
