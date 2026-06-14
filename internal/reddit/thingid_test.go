package reddit

import "testing"

func TestNormalizePostThingID(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"bare id gets t3_", "abc123", "t3_abc123"},
		{"t3_ preserved (no double prefix)", "t3_abc123", "t3_abc123"},
		{"t1_ preserved (post ops can target comments)", "t1_def456", "t1_def456"},
		{"empty id", "", "t3_"},
		{"prefix-like but not a prefix", "t3abc", "t3_t3abc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizePostThingID(tt.in); got != tt.want {
				t.Errorf("NormalizePostThingID(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNormalizeCommentThingID(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"bare id gets t1_", "def456", "t1_def456"},
		{"t1_ preserved", "t1_def456", "t1_def456"},
		{"empty id", "", "t1_"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeCommentThingID(tt.in); got != tt.want {
				t.Errorf("NormalizeCommentThingID(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestStripPostPrefix(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"strips t3_", "t3_abc123", "abc123"},
		{"bare id unchanged", "abc123", "abc123"},
		{"t1_ untouched", "t1_def", "t1_def"},
		{"only one prefix stripped", "t3_t3_abc", "t3_abc"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := StripPostPrefix(tt.in); got != tt.want {
				t.Errorf("StripPostPrefix(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// commentThingID is the decisions §3 FIX: comment ops accept bare or
// t1_-prefixed ids; a t3_-prefixed input errors instead of producing
// "t1_t3_…".
func TestCommentThingID(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"bare id gets t1_", "def456", "t1_def456", false},
		{"t1_ preserved", "t1_def456", "t1_def456", false},
		{"t3_ rejected with clear error (FIXED)", "t3_abc123", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := commentThingID(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("commentThingID(%q) expected error, got %q", tt.in, got)
				}
				want := `Invalid comment ID "t3_abc123": "t3_" is a post ID prefix. Provide a bare comment ID or one prefixed with "t1_".`
				if err.Error() != want {
					t.Errorf("error = %q, want %q", err.Error(), want)
				}
				return
			}
			if err != nil {
				t.Fatalf("commentThingID(%q) unexpected error: %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("commentThingID(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
