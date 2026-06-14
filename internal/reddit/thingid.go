package reddit

import "strings"

// Thing-ID normalization rules (.spec/client.md §4 "Thing-ID normalization
// rules (canonical)", as amended by .spec/decisions.md §3). Reddit fullnames
// prefix posts with "t3_" and comments with "t1_". Per decisions §3,
// double-prefixing is prevented:
//
//   - comment ops (DeleteComment/EditComment) reject a "t3_"-prefixed input
//     with a clear error instead of producing "t1_t3_…";
//   - GetPost/GetPostComments/CheckPostExists strip a leading "t3_" instead
//     of interpolating "t3_t3_…".

// NormalizePostThingID returns id unchanged when it already starts with
// "t3_" or "t1_", otherwise prepends "t3_". Used by CreatePost result
// handling, ReplyToPost, EditPost and DeletePost (so those methods can also
// target comments when handed a t1_ id). Never double-prefixes.
func NormalizePostThingID(id string) string {
	if strings.HasPrefix(id, "t3_") || strings.HasPrefix(id, "t1_") {
		return id
	}
	return "t3_" + id
}

// NormalizeCommentThingID returns id unchanged when it already starts with
// "t1_", otherwise prepends "t1_". Used by DeleteComment/EditComment before
// delegating to DeletePost/EditPost.
//
// Note (decisions §3): DeleteComment/EditComment reject "t3_"-prefixed
// inputs BEFORE calling this function, so a broken "t1_t3_…" id can never be
// produced through the client methods. This function itself keeps the simple
// documented mapping for any other input.
func NormalizeCommentThingID(id string) string {
	if strings.HasPrefix(id, "t1_") {
		return id
	}
	return "t1_" + id
}

// StripPostPrefix removes a single leading "t3_" if present. Used by the
// ReplyToPost existence preflight before calling CheckPostExists, and
// (decisions §3) by GetPost, GetPostComments and CheckPostExists so prefixed
// ids never double-prefix.
func StripPostPrefix(id string) string {
	return strings.TrimPrefix(id, "t3_")
}
