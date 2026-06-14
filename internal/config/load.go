// This file holds the implementation details behind the exported API in
// config.go: env lookup helpers that apply a default only when a variable is
// unset (a set-but-empty value is preserved), permissive number parsing for
// REDDIT_CACHE_MAX_MB / PORT, and the User-Agent format regex.
package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// defaultCacheMaxMB is the REDDIT_CACHE_MAX_MB fallback (also used when the
// configured value is non-finite or <= 0 — .spec/cache-safemode.md §1.2).
const defaultCacheMaxMB = 50

// userAgentPattern is Reddit's recommended User-Agent format,
// `platform:app_id:version (by /u/username)` — verbatim from
// .spec/client.md §5 (`/^[\w-]+:[\w-]+:[\d.]+ \(by \/u\/\w+\)$/`).
var userAgentPattern = regexp.MustCompile(`^[\w-]+:[\w-]+:[\d.]+ \(by /u/\w+\)$`)

// load implements Load; see the contract on the exported stub in config.go.
func load(version string) (*Config, error) {
	// os.LookupEnv preserves the distinction between unset and set-but-empty
	// where the logic depends on it (authenticated-mode gate, OAUTH_TOKEN,
	// bot footer, write creds).
	clientID, clientIDSet := os.LookupEnv(EnvClientID)
	clientSecret, clientSecretSet := os.LookupEnv(EnvClientSecret)
	customUserAgent := os.Getenv(EnvUserAgent)
	username := os.Getenv(EnvUsername)
	password := os.Getenv(EnvPassword)
	_, usernameSet := os.LookupEnv(EnvUsername)
	_, passwordSet := os.LookupEnv(EnvPassword)

	// Validation order: auth mode, then safe mode, then the
	// authenticated-mode credential gate (.spec/client.md §2 step 1).
	// Comparisons are exact (case-sensitive, no trim); a set-but-empty value
	// is NOT defaulted (only an unset variable is) and is therefore invalid.
	authMode := AuthMode(lookupOr(EnvAuthMode, string(AuthModeAuto)))
	switch authMode {
	case AuthModeAuto, AuthModeAuthenticated, AuthModeAnonymous:
	default:
		return nil, fmt.Errorf(
			"[Error] Invalid REDDIT_AUTH_MODE: %s\n[Error] Valid options are: auto, authenticated, anonymous",
			authMode)
	}

	safeModeLevel := SafeModeLevel(lookupOr(EnvSafeMode, string(SafeModeStandard)))
	switch safeModeLevel {
	case SafeModeOff, SafeModeStandard, SafeModeStrict:
	default:
		return nil, fmt.Errorf(
			"[Error] Invalid REDDIT_SAFE_MODE: %s\n[Error] Valid options are: off, standard, strict",
			safeModeLevel)
	}

	// The gate checks presence, not non-emptiness: it fails only when either
	// REDDIT_CLIENT_ID or REDDIT_CLIENT_SECRET is unset. Set-but-empty
	// credentials pass this gate (and simply yield HasCredentials == false).
	if authMode == AuthModeAuthenticated && (!clientIDSet || !clientSecretSet) {
		return nil, errors.New("[Error] Authenticated mode requires REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET")
	}

	hasCredentials := clientID != "" && clientSecret != ""

	userAgent := BuildUserAgent(customUserAgent, username, version)

	safeMode := BuildSafeModeConfig(safeModeLevel)

	// Bot disclosure: only the exact value "auto" enables; anything else
	// (including invalid values) silently behaves as off, with no error.
	// The footer override applies the default only when unset: a set-but-empty
	// REDDIT_BOT_FOOTER yields an empty footer (which disables appending).
	botMode := BotDisclosureMode(lookupOr(EnvBotDisclosure, string(BotDisclosureOff)))
	botDisclosure := BotDisclosureConfig{Enabled: botMode == BotDisclosureAuto}
	if botDisclosure.Enabled {
		botDisclosure.Footer = lookupOr(EnvBotFooter, DefaultBotFooter)
	}

	// Cache: enabled by default. Decisions §10: "off", "false", and "0" all
	// disable; any other value enables.
	cacheRaw := lookupOr(EnvCache, "on")
	cache := CacheConfig{
		Enabled:  cacheRaw != "off" && cacheRaw != "false" && cacheRaw != "0",
		MaxBytes: parseCacheMaxBytes(lookupOr(EnvCacheMaxMB, strconv.Itoa(defaultCacheMaxMB))),
	}

	transportType := os.Getenv(EnvTransportType)

	oauthToken, oauthTokenSet := os.LookupEnv(EnvOAuthToken)
	oauthTokenGenerated := false
	if !oauthTokenSet {
		oauthToken = GenerateOAuthToken()
		oauthTokenGenerated = true
	}

	return &Config{
		Version: version,

		ClientID:       clientID,
		ClientSecret:   clientSecret,
		HasCredentials: hasCredentials,

		UserAgent: userAgent,

		Username:             username,
		Password:             password,
		WriteCredsConfigured: usernameSet && passwordSet,

		AuthMode:      authMode,
		SafeMode:      safeMode,
		BotDisclosure: botDisclosure,
		Cache:         cache,

		TransportType: transportType,
		HTTPMode:      transportType == "httpStream" || transportType == "http",
		Port:          parsePort(lookupOr(EnvPort, "3000")),
		Host:          lookupOr(EnvHost, "127.0.0.1"),

		OAuthEnabled:        os.Getenv(EnvOAuthEnabled) == "true",
		OAuthToken:          oauthToken,
		OAuthTokenGenerated: oauthTokenGenerated,
	}, nil
}

// buildUserAgent implements BuildUserAgent; see the contract in config.go.
// A non-empty customAgent is always returned verbatim (validation only warns
// on stderr, never rejects).
func buildUserAgent(customAgent, username, version string) string {
	if customAgent != "" {
		if !userAgentPattern.MatchString(customAgent) {
			fmt.Fprintln(os.Stderr, "[Warning] User-Agent does not follow Reddit's recommended format")
			fmt.Fprintln(os.Stderr, "[Warning] Recommended: 'platform:app_id:version (by /u/username)'")
			fmt.Fprintln(os.Stderr, "[Warning] Non-standard User-Agents may increase ban risk")
			if username != "" {
				fmt.Fprintf(os.Stderr, "[Warning] Consider using: 'go:reddit-mcp-go:%s (by /u/%s)'\n", version, username)
			}
		}
		return customAgent
	}
	if username != "" {
		agent := fmt.Sprintf("go:reddit-mcp-go:%s (by /u/%s)", version, username)
		fmt.Fprintf(os.Stderr, "[Setup] Auto-generated User-Agent: %s\n", agent)
		return agent
	}
	agent := fmt.Sprintf("go:reddit-mcp-go:%s (by /u/anonymous)", version)
	fmt.Fprintln(os.Stderr, "[Setup] No REDDIT_USERNAME set — using anonymous User-Agent. Set REDDIT_USERNAME for a personalized agent.")
	return agent
}

// lookupOr returns the value of the env var named key, applying def only when
// the variable is unset; a set-but-empty value is returned as "".
func lookupOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

// parseCacheMaxBytes parses the configured MB value and converts it to bytes
// (* 1024 * 1024). Non-numeric, NaN, infinite, zero, and negative values fall
// back to 50 MB; fractional MB values are honored (0.5 → 524288).
func parseCacheMaxBytes(raw string) int64 {
	mb := parseNumber(raw)
	if math.IsNaN(mb) || math.IsInf(mb, 0) || mb <= 0 {
		mb = defaultCacheMaxMB
	}
	return int64(mb * 1024 * 1024)
}

// parseNumber parses a numeric string permissively for the inputs that matter
// here: surrounding whitespace is ignored, the empty string is 0, valid decimal
// / exponent forms parse as float64, and anything else (including bare hex
// literals) is NaN — those fall back to the default either way.
func parseNumber(raw string) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return math.NaN()
	}
	return f
}

// parsePort parses PORT permissively: leading whitespace and an optional sign
// are accepted and digits are consumed up to the first non-digit ("8080abc" →
// 8080). When there are no leading digits, it falls back to 3000.
func parsePort(raw string) int {
	s := strings.TrimSpace(raw)
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	j := i
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	if j == i {
		return 3000
	}
	n, err := strconv.Atoi(s[:j])
	if err != nil {
		return 3000
	}
	return n
}
