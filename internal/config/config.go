// Package config parses every environment variable understood by the server
// and exposes the resulting immutable Config.
//
// The contract (env var names, defaults, validation messages, exit semantics)
// is .spec/client.md §1, §5, §8, covering client setup and User-Agent
// construction. NOTE: per that spec, the code default for REDDIT_SAFE_MODE is
// "standard".
package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// Environment variable names (verbatim from .spec/client.md §1).
const (
	EnvClientID      = "REDDIT_CLIENT_ID"
	EnvClientSecret  = "REDDIT_CLIENT_SECRET"
	EnvUserAgent     = "REDDIT_USER_AGENT"
	EnvUsername      = "REDDIT_USERNAME"
	EnvPassword      = "REDDIT_PASSWORD"
	EnvAuthMode      = "REDDIT_AUTH_MODE"
	EnvSafeMode      = "REDDIT_SAFE_MODE"
	EnvBotDisclosure = "REDDIT_BOT_DISCLOSURE"
	EnvBotFooter     = "REDDIT_BOT_FOOTER"
	EnvCache         = "REDDIT_CACHE"
	EnvCacheMaxMB    = "REDDIT_CACHE_MAX_MB"
	EnvTransportType = "TRANSPORT_TYPE"
	EnvPort          = "PORT"
	EnvHost          = "HOST"
	EnvOAuthEnabled  = "OAUTH_ENABLED"
	EnvOAuthToken    = "OAUTH_TOKEN"
)

// AuthMode selects how the Reddit client authenticates reads.
type AuthMode string

const (
	AuthModeAuto          AuthMode = "auto"
	AuthModeAuthenticated AuthMode = "authenticated"
	AuthModeAnonymous     AuthMode = "anonymous"
)

// SafeModeLevel is the REDDIT_SAFE_MODE tier.
type SafeModeLevel string

const (
	SafeModeOff      SafeModeLevel = "off"
	SafeModeStandard SafeModeLevel = "standard"
	SafeModeStrict   SafeModeLevel = "strict"
)

// BotDisclosureMode is the REDDIT_BOT_DISCLOSURE value. Only the exact string
// "auto" enables disclosure; every other value silently behaves as "off"
// (no validation error — .spec/cache-safemode.md §3.1).
type BotDisclosureMode string

const (
	BotDisclosureAuto BotDisclosureMode = "auto"
	BotDisclosureOff  BotDisclosureMode = "off"
)

// DefaultBotFooter is the verbatim default disclosure footer, including the
// leading blank lines and the U+1F916 emoji (.spec/cache-safemode.md §3.1).
const DefaultBotFooter = "\n\n---\n^(🤖 I am a bot | Built with) [^reddit-mcp-go](https://github.com/ngoldo/reddit-mcp-go)"

// SafeModeConfig is the resolved safe-mode tier (.spec/cache-safemode.md §2.1).
//
//	mode      enabled  WriteDelay  DuplicateCheck  MaxRecentHashes
//	off       false    0           false           10
//	standard  true     2s          true            10
//	strict    true     5s          true            20
type SafeModeConfig struct {
	Enabled         bool
	Mode            SafeModeLevel
	WriteDelay      time.Duration
	DuplicateCheck  bool
	MaxRecentHashes int
}

// BotDisclosureConfig is the resolved bot-disclosure setting.
// When disabled, Footer must be "".
type BotDisclosureConfig struct {
	Enabled bool
	Footer  string
}

// CacheConfig is the resolved response-cache setting.
// Enabled is true for ANY REDDIT_CACHE value except the literal "off".
// MaxBytes = REDDIT_CACHE_MAX_MB * 1024 * 1024 (default 50; non-finite or
// <= 0 values fall back to 50; fractional MB honored).
type CacheConfig struct {
	Enabled  bool
	MaxBytes int64
}

// Config is the fully parsed and validated server configuration.
type Config struct {
	// Version is the build-time version injected via -ldflags into
	// main.Version and threaded through Load. Used in the auto-generated
	// User-Agent and in test_connection output.
	Version string

	// ClientID / ClientSecret are the Reddit OAuth app credentials.
	// Unset env vars are coalesced to "".
	ClientID     string
	ClientSecret string
	// HasCredentials = ClientID != "" && ClientSecret != "".
	HasCredentials bool

	// UserAgent is the result of BuildUserAgent (custom value used verbatim,
	// otherwise auto-generated).
	UserAgent string

	// Username / Password are the Reddit account credentials for write ops
	// (password grant). Empty when unset.
	Username string
	Password string
	// WriteCredsConfigured reports whether both REDDIT_USERNAME and
	// REDDIT_PASSWORD are PRESENT in the environment. This is a presence
	// check, so a set-but-empty variable still counts. The MCP write-tool
	// gate uses this field (.spec/client.md §6 layer 1).
	WriteCredsConfigured bool

	AuthMode      AuthMode
	SafeMode      SafeModeConfig
	BotDisclosure BotDisclosureConfig
	Cache         CacheConfig

	// TransportType is the raw TRANSPORT_TYPE env value ("" when unset).
	TransportType string
	// HTTPMode is true iff TransportType is exactly "httpStream" or "http";
	// everything else (including unset) means stdio.
	HTTPMode bool
	Port     int    // PORT, default 3000
	Host     string // HOST, default "127.0.0.1"

	// OAuthEnabled is true iff OAUTH_ENABLED is exactly "true".
	OAuthEnabled bool
	// OAuthToken is OAUTH_TOKEN, or a generated 32-byte (64 hex chars) token
	// when unset. Generated regardless of OAuthEnabled.
	OAuthToken string
	// OAuthTokenGenerated is true when OAuthToken was auto-generated; main
	// logs "[Auth] Generated OAuth token: <token>" to stderr only when the
	// gate is enabled AND the token was generated.
	OAuthTokenGenerated bool
}

// Load reads, validates and resolves all environment variables listed above.
// version is the build-time version string (main.Version).
//
// Validation failures return an error whose message contains the verbatim
// stderr lines from .spec/client.md §1, newline-separated; main prints the
// message and exits 1:
//
//	[Error] Invalid REDDIT_AUTH_MODE: <value>
//	[Error] Valid options are: auto, authenticated, anonymous
//
//	[Error] Invalid REDDIT_SAFE_MODE: <value>
//	[Error] Valid options are: off, standard, strict
//
//	[Error] Authenticated mode requires REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET
//
// All other inputs degrade silently per the spec (e.g. invalid
// REDDIT_BOT_DISCLOSURE behaves as off, invalid REDDIT_CACHE_MAX_MB falls
// back to 50). Load never errors for a missing .env file — godotenv loading
// happens in main before Load runs.
func Load(version string) (*Config, error) {
	return load(version)
}

// BuildUserAgent implements .spec/client.md §5:
//
//  1. customAgent != "" → used verbatim. Validate against the recommended
//     regex `^[\w-]+:[\w-]+:[\d.]+ \(by /u/\w+\)$`; on mismatch log stderr
//     warnings (never fatal):
//     [Warning] User-Agent does not follow Reddit's recommended format
//     [Warning] Recommended: 'platform:app_id:version (by /u/username)'
//     [Warning] Non-standard User-Agents may increase ban risk
//     and, only when username != "":
//     [Warning] Consider using: 'go:reddit-mcp-go:<version> (by /u/<username>)'
//  2. else username != "" → "go:reddit-mcp-go:<version> (by /u/<username>)",
//     logging "[Setup] Auto-generated User-Agent: <agent>".
//  3. else → "go:reddit-mcp-go:<version> (by /u/anonymous)", logging
//     "[Setup] No REDDIT_USERNAME set — using anonymous User-Agent. Set REDDIT_USERNAME for a personalized agent."
//
// Decision: the platform token is "go" and the app id "reddit-mcp-go"; the
// platform:app:version (by /u/user) shape is preserved per the spec.
func BuildUserAgent(customAgent, username, version string) string {
	return buildUserAgent(customAgent, username, version)
}

// BuildSafeModeConfig maps a (valid) SafeModeLevel to its tier table row.
// See the SafeModeConfig doc comment for exact values.
func BuildSafeModeConfig(mode SafeModeLevel) SafeModeConfig {
	switch mode {
	case SafeModeStandard:
		return SafeModeConfig{
			Enabled:         true,
			Mode:            SafeModeStandard,
			WriteDelay:      2 * time.Second,
			DuplicateCheck:  true,
			MaxRecentHashes: 10,
		}
	case SafeModeStrict:
		return SafeModeConfig{
			Enabled:         true,
			Mode:            SafeModeStrict,
			WriteDelay:      5 * time.Second,
			DuplicateCheck:  true,
			MaxRecentHashes: 20,
		}
	default:
		// Load validates the level before calling, so this branch only ever
		// sees SafeModeOff; it carries the inert off-tier row (delay 0, no
		// duplicate check, window 10).
		return SafeModeConfig{
			Enabled:         false,
			Mode:            mode,
			WriteDelay:      0,
			DuplicateCheck:  false,
			MaxRecentHashes: 10,
		}
	}
}

// GenerateOAuthToken returns 32 cryptographically random bytes hex-encoded
// (a 64-character lowercase hex string), using crypto/rand + encoding/hex;
// panic on rand failure (cannot continue safely).
func GenerateOAuthToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("config: failed to generate OAuth token: %v", err))
	}
	return hex.EncodeToString(b[:])
}
