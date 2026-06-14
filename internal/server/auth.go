package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// BearerTokenMiddleware implements the HTTP bearer gate from
// .spec/cache-safemode.md §4 (MCP transport protection; unrelated to
// Reddit's own OAuth). Installed by main only when OAUTH_ENABLED == "true".
//
// Algorithm (exact):
//
//  1. The Authorization header must start with the exact prefix "Bearer "
//     (capital B, single space). Failure → 401 with reason
//     "Missing or invalid Authorization header".
//  2. Presented token = everything after the 7-char prefix, no trimming.
//  3. SHA-256 both the presented and expected tokens, then compare the
//     32-byte digests with crypto/subtle.ConstantTimeCompare (hash-first
//     normalizes lengths, making the constant-time compare safe for
//     different-length inputs). Mismatch → 403 with reason "Invalid token".
//
// RESPONSE FORMAT: the reason string is written as the response body, with
// the matching status code. No WWW-Authenticate header is set.
func BearerTokenMiddleware(expectedToken string) func(http.Handler) http.Handler {
	expectedHash := sha256.Sum256([]byte(expectedToken))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if !strings.HasPrefix(authHeader, "Bearer ") {
				http.Error(w, "Missing or invalid Authorization header", http.StatusUnauthorized)
				return
			}
			tokenHash := sha256.Sum256([]byte(authHeader[len("Bearer "):]))
			if subtle.ConstantTimeCompare(tokenHash[:], expectedHash[:]) != 1 {
				http.Error(w, "Invalid token", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
