package config

import (
	"bytes"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// allEnvVars is every variable Load consults; tests start from a fully
// unset environment so the developer's real shell config cannot leak in.
var allEnvVars = []string{
	EnvClientID, EnvClientSecret, EnvUserAgent, EnvUsername, EnvPassword,
	EnvAuthMode, EnvSafeMode, EnvBotDisclosure, EnvBotFooter,
	EnvCache, EnvCacheMaxMB, EnvTransportType, EnvPort, EnvHost,
	EnvOAuthEnabled, EnvOAuthToken,
}

// clearEnv unsets every config env var for the duration of the test.
// t.Setenv registers the restore-on-cleanup; os.Unsetenv then removes the
// variable so lookups see "unset" rather than "set but empty".
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range allEnvVars {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

// setEnv applies the given variables (an empty value means set-but-empty).
func setEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// captureStderr swaps os.Stderr for a pipe while fn runs and returns
// everything written to it. BuildUserAgent's warnings and setup lines go to
// stderr per the spec; this is how the tests observe them.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stderr = w
	defer func() { os.Stderr = old }()
	fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	return buf.String()
}

// mustLoad runs Load (with stderr swallowed) and fails the test on error.
func mustLoad(t *testing.T, version string) *Config {
	t.Helper()
	var cfg *Config
	var err error
	captureStderr(t, func() { cfg, err = Load(version) })
	if err != nil {
		t.Fatalf("Load(%q) returned error: %v", version, err)
	}
	return cfg
}

// loadErr runs Load (with stderr swallowed) and returns the error message,
// failing the test if Load unexpectedly succeeds.
func loadErr(t *testing.T) string {
	t.Helper()
	var err error
	captureStderr(t, func() { _, err = Load("1.0.0") })
	if err == nil {
		t.Fatal("Load succeeded, want validation error")
	}
	return err.Error()
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	cfg := mustLoad(t, "1.4.8")

	if cfg.Version != "1.4.8" {
		t.Errorf("Version = %q, want %q", cfg.Version, "1.4.8")
	}
	if cfg.ClientID != "" || cfg.ClientSecret != "" {
		t.Errorf("ClientID/ClientSecret = %q/%q, want empty", cfg.ClientID, cfg.ClientSecret)
	}
	if cfg.HasCredentials {
		t.Error("HasCredentials = true, want false")
	}
	if want := "go:reddit-mcp-go:1.4.8 (by /u/anonymous)"; cfg.UserAgent != want {
		t.Errorf("UserAgent = %q, want %q", cfg.UserAgent, want)
	}
	if cfg.Username != "" || cfg.Password != "" || cfg.WriteCredsConfigured {
		t.Errorf("write creds = %q/%q (configured=%v), want empty/unconfigured",
			cfg.Username, cfg.Password, cfg.WriteCredsConfigured)
	}
	if cfg.AuthMode != AuthModeAuto {
		t.Errorf("AuthMode = %q, want auto", cfg.AuthMode)
	}
	// REDDIT_SAFE_MODE defaults to "standard" (code default, not the docs'
	// claimed "off") — decisions.md §13.
	wantSafe := SafeModeConfig{Enabled: true, Mode: SafeModeStandard, WriteDelay: 2 * time.Second, DuplicateCheck: true, MaxRecentHashes: 10}
	if cfg.SafeMode != wantSafe {
		t.Errorf("SafeMode = %+v, want %+v", cfg.SafeMode, wantSafe)
	}
	if cfg.BotDisclosure != (BotDisclosureConfig{Enabled: false, Footer: ""}) {
		t.Errorf("BotDisclosure = %+v, want disabled with empty footer", cfg.BotDisclosure)
	}
	if !cfg.Cache.Enabled || cfg.Cache.MaxBytes != 50*1024*1024 {
		t.Errorf("Cache = %+v, want enabled with %d bytes", cfg.Cache, 50*1024*1024)
	}
	if cfg.TransportType != "" || cfg.HTTPMode {
		t.Errorf("TransportType/HTTPMode = %q/%v, want \"\"/false (stdio)", cfg.TransportType, cfg.HTTPMode)
	}
	if cfg.Port != 3000 {
		t.Errorf("Port = %d, want 3000", cfg.Port)
	}
	if cfg.Host != "127.0.0.1" {
		t.Errorf("Host = %q, want 127.0.0.1", cfg.Host)
	}
	if cfg.OAuthEnabled {
		t.Error("OAuthEnabled = true, want false")
	}
	if !cfg.OAuthTokenGenerated {
		t.Error("OAuthTokenGenerated = false, want true when OAUTH_TOKEN unset")
	}
	if len(cfg.OAuthToken) != 64 {
		t.Errorf("generated OAuthToken length = %d, want 64", len(cfg.OAuthToken))
	}
}

func TestLoadAuthModeValidation(t *testing.T) {
	const invalidSuffix = "\n[Error] Valid options are: auto, authenticated, anonymous"

	tests := []struct {
		name    string
		env     map[string]string
		want    AuthMode
		wantErr string // "" means success
	}{
		{name: "unset defaults to auto", env: nil, want: AuthModeAuto},
		{name: "auto", env: map[string]string{EnvAuthMode: "auto"}, want: AuthModeAuto},
		{name: "anonymous", env: map[string]string{EnvAuthMode: "anonymous"}, want: AuthModeAnonymous},
		{
			name: "authenticated with creds",
			env: map[string]string{
				EnvAuthMode: "authenticated", EnvClientID: "id", EnvClientSecret: "secret",
			},
			want: AuthModeAuthenticated,
		},
		{
			// The default only applies when unset: set-but-empty is NOT defaulted and is invalid.
			name:    "set-but-empty is invalid, not defaulted",
			env:     map[string]string{EnvAuthMode: ""},
			wantErr: "[Error] Invalid REDDIT_AUTH_MODE: " + invalidSuffix,
		},
		{
			name:    "case-sensitive",
			env:     map[string]string{EnvAuthMode: "Auto"},
			wantErr: "[Error] Invalid REDDIT_AUTH_MODE: Auto" + invalidSuffix,
		},
		{
			name:    "no trimming",
			env:     map[string]string{EnvAuthMode: " auto"},
			wantErr: "[Error] Invalid REDDIT_AUTH_MODE:  auto" + invalidSuffix,
		},
		{
			name:    "garbage",
			env:     map[string]string{EnvAuthMode: "bogus"},
			wantErr: "[Error] Invalid REDDIT_AUTH_MODE: bogus" + invalidSuffix,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			setEnv(t, tt.env)
			if tt.wantErr != "" {
				if got := loadErr(t); got != tt.wantErr {
					t.Errorf("error = %q, want %q", got, tt.wantErr)
				}
				return
			}
			if cfg := mustLoad(t, "1.0.0"); cfg.AuthMode != tt.want {
				t.Errorf("AuthMode = %q, want %q", cfg.AuthMode, tt.want)
			}
		})
	}
}

func TestLoadSafeModeValidation(t *testing.T) {
	const invalidSuffix = "\n[Error] Valid options are: off, standard, strict"

	tests := []struct {
		name    string
		env     map[string]string
		want    SafeModeConfig
		wantErr string
	}{
		{
			name: "unset defaults to standard",
			env:  nil,
			want: SafeModeConfig{Enabled: true, Mode: SafeModeStandard, WriteDelay: 2 * time.Second, DuplicateCheck: true, MaxRecentHashes: 10},
		},
		{
			name: "off",
			env:  map[string]string{EnvSafeMode: "off"},
			want: SafeModeConfig{Enabled: false, Mode: SafeModeOff, WriteDelay: 0, DuplicateCheck: false, MaxRecentHashes: 10},
		},
		{
			name: "strict",
			env:  map[string]string{EnvSafeMode: "strict"},
			want: SafeModeConfig{Enabled: true, Mode: SafeModeStrict, WriteDelay: 5 * time.Second, DuplicateCheck: true, MaxRecentHashes: 20},
		},
		{
			name:    "set-but-empty is invalid, not defaulted",
			env:     map[string]string{EnvSafeMode: ""},
			wantErr: "[Error] Invalid REDDIT_SAFE_MODE: " + invalidSuffix,
		},
		{
			name:    "case-sensitive",
			env:     map[string]string{EnvSafeMode: "Standard"},
			wantErr: "[Error] Invalid REDDIT_SAFE_MODE: Standard" + invalidSuffix,
		},
		{
			name:    "garbage",
			env:     map[string]string{EnvSafeMode: "aggressive"},
			wantErr: "[Error] Invalid REDDIT_SAFE_MODE: aggressive" + invalidSuffix,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			setEnv(t, tt.env)
			if tt.wantErr != "" {
				if got := loadErr(t); got != tt.wantErr {
					t.Errorf("error = %q, want %q", got, tt.wantErr)
				}
				return
			}
			if cfg := mustLoad(t, "1.0.0"); cfg.SafeMode != tt.want {
				t.Errorf("SafeMode = %+v, want %+v", cfg.SafeMode, tt.want)
			}
		})
	}
}

func TestLoadAuthenticatedCredentialGate(t *testing.T) {
	const wantErr = "[Error] Authenticated mode requires REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET"

	t.Run("missing both", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvAuthMode: "authenticated"})
		if got := loadErr(t); got != wantErr {
			t.Errorf("error = %q, want %q", got, wantErr)
		}
	})

	t.Run("missing secret", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvAuthMode: "authenticated", EnvClientID: "id"})
		if got := loadErr(t); got != wantErr {
			t.Errorf("error = %q, want %q", got, wantErr)
		}
	})

	t.Run("set-but-empty creds pass the gate (presence check)", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvAuthMode: "authenticated", EnvClientID: "", EnvClientSecret: ""})
		cfg := mustLoad(t, "1.0.0")
		if cfg.HasCredentials {
			t.Error("HasCredentials = true for empty creds, want false")
		}
	})

	t.Run("real creds", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvAuthMode: "authenticated", EnvClientID: "id", EnvClientSecret: "secret"})
		cfg := mustLoad(t, "1.0.0")
		if !cfg.HasCredentials {
			t.Error("HasCredentials = false, want true")
		}
		if cfg.ClientID != "id" || cfg.ClientSecret != "secret" {
			t.Errorf("creds = %q/%q, want id/secret", cfg.ClientID, cfg.ClientSecret)
		}
	})

	t.Run("auto mode never requires creds", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvAuthMode: "auto", EnvClientID: "id"}) // only one half
		cfg := mustLoad(t, "1.0.0")
		if cfg.HasCredentials {
			t.Error("HasCredentials = true with only client id, want false")
		}
	})
}

func TestLoadValidationOrder(t *testing.T) {
	t.Run("auth mode error precedes safe mode error", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvAuthMode: "bad", EnvSafeMode: "worse"})
		if got := loadErr(t); !strings.Contains(got, "REDDIT_AUTH_MODE") {
			t.Errorf("error = %q, want the REDDIT_AUTH_MODE error first", got)
		}
	})
	t.Run("safe mode error precedes authenticated creds error", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvAuthMode: "authenticated", EnvSafeMode: "worse"})
		if got := loadErr(t); !strings.Contains(got, "REDDIT_SAFE_MODE") {
			t.Errorf("error = %q, want the REDDIT_SAFE_MODE error first", got)
		}
	})
}

func TestLoadCacheEnabled(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string // nil = unset
		want bool
	}{
		{name: "unset defaults on", env: nil, want: true},
		{name: "on", env: map[string]string{EnvCache: "on"}, want: true},
		{name: "off disables", env: map[string]string{EnvCache: "off"}, want: false},
		// decisions.md §10: "false" and "0" also disable.
		{name: "false disables", env: map[string]string{EnvCache: "false"}, want: false},
		{name: "0 disables", env: map[string]string{EnvCache: "0"}, want: false},
		{name: "case-sensitive OFF stays on", env: map[string]string{EnvCache: "OFF"}, want: true},
		{name: "set-but-empty stays on", env: map[string]string{EnvCache: ""}, want: true},
		{name: "garbage stays on", env: map[string]string{EnvCache: "no"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			setEnv(t, tt.env)
			if cfg := mustLoad(t, "1.0.0"); cfg.Cache.Enabled != tt.want {
				t.Errorf("Cache.Enabled = %v, want %v", cfg.Cache.Enabled, tt.want)
			}
		})
	}
}

func TestLoadCacheMaxBytes(t *testing.T) {
	const defaultBytes = 50 * 1024 * 1024

	tests := []struct {
		name string
		env  map[string]string // nil = unset
		want int64
	}{
		{name: "unset defaults to 50MB", env: nil, want: defaultBytes},
		{name: "integer MB", env: map[string]string{EnvCacheMaxMB: "10"}, want: 10 * 1024 * 1024},
		{name: "fractional MB honored", env: map[string]string{EnvCacheMaxMB: "0.5"}, want: 524288},
		{name: "exponent form honored", env: map[string]string{EnvCacheMaxMB: "1e2"}, want: 100 * 1024 * 1024},
		{name: "surrounding whitespace ignored", env: map[string]string{EnvCacheMaxMB: " 25 "}, want: 25 * 1024 * 1024},
		{name: "zero falls back", env: map[string]string{EnvCacheMaxMB: "0"}, want: defaultBytes},
		{name: "negative falls back", env: map[string]string{EnvCacheMaxMB: "-3"}, want: defaultBytes},
		{name: "non-numeric falls back", env: map[string]string{EnvCacheMaxMB: "abc"}, want: defaultBytes},
		{name: "set-but-empty falls back (empty string parses as 0)", env: map[string]string{EnvCacheMaxMB: ""}, want: defaultBytes},
		{name: "Infinity falls back", env: map[string]string{EnvCacheMaxMB: "Infinity"}, want: defaultBytes},
		{name: "NaN falls back", env: map[string]string{EnvCacheMaxMB: "NaN"}, want: defaultBytes},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			setEnv(t, tt.env)
			if cfg := mustLoad(t, "1.0.0"); cfg.Cache.MaxBytes != tt.want {
				t.Errorf("Cache.MaxBytes = %d, want %d", cfg.Cache.MaxBytes, tt.want)
			}
		})
	}
}

func TestLoadBotDisclosure(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want BotDisclosureConfig
	}{
		{name: "unset is off with empty footer", env: nil, want: BotDisclosureConfig{Enabled: false, Footer: ""}},
		{name: "auto enables with default footer", env: map[string]string{EnvBotDisclosure: "auto"}, want: BotDisclosureConfig{Enabled: true, Footer: DefaultBotFooter}},
		{
			name: "auto with custom footer",
			env:  map[string]string{EnvBotDisclosure: "auto", EnvBotFooter: "\n\n^custom"},
			want: BotDisclosureConfig{Enabled: true, Footer: "\n\n^custom"},
		},
		{
			// set-but-empty footer is used as-is (and disables appending).
			name: "auto with set-but-empty footer",
			env:  map[string]string{EnvBotDisclosure: "auto", EnvBotFooter: ""},
			want: BotDisclosureConfig{Enabled: true, Footer: ""},
		},
		{name: "off", env: map[string]string{EnvBotDisclosure: "off"}, want: BotDisclosureConfig{Enabled: false, Footer: ""}},
		// Invalid values silently behave as off — no validation error.
		{name: "invalid value silently off", env: map[string]string{EnvBotDisclosure: "true"}, want: BotDisclosureConfig{Enabled: false, Footer: ""}},
		{name: "case-sensitive AUTO is off", env: map[string]string{EnvBotDisclosure: "AUTO"}, want: BotDisclosureConfig{Enabled: false, Footer: ""}},
		{
			name: "footer ignored when disclosure off",
			env:  map[string]string{EnvBotFooter: "\n\n^custom"},
			want: BotDisclosureConfig{Enabled: false, Footer: ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			setEnv(t, tt.env)
			if cfg := mustLoad(t, "1.0.0"); cfg.BotDisclosure != tt.want {
				t.Errorf("BotDisclosure = %+v, want %+v", cfg.BotDisclosure, tt.want)
			}
		})
	}
}

func TestDefaultBotFooterVerbatim(t *testing.T) {
	// Pinned byte-for-byte from .spec/cache-safemode.md §3.1, including the
	// leading blank lines and the U+1F916 emoji.
	want := "\n\n---\n^(\U0001F916 I am a bot | Built with) [^reddit-mcp-go](https://github.com/ngoldo/reddit-mcp-go)"
	if DefaultBotFooter != want {
		t.Errorf("DefaultBotFooter = %q, want %q", DefaultBotFooter, want)
	}
}

func TestLoadTransport(t *testing.T) {
	tests := []struct {
		name     string
		env      map[string]string
		wantRaw  string
		wantHTTP bool
	}{
		{name: "unset is stdio", env: nil, wantRaw: "", wantHTTP: false},
		{name: "httpStream", env: map[string]string{EnvTransportType: "httpStream"}, wantRaw: "httpStream", wantHTTP: true},
		{name: "http", env: map[string]string{EnvTransportType: "http"}, wantRaw: "http", wantHTTP: true},
		{name: "stdio explicit", env: map[string]string{EnvTransportType: "stdio"}, wantRaw: "stdio", wantHTTP: false},
		{name: "case-sensitive HTTP is stdio", env: map[string]string{EnvTransportType: "HTTP"}, wantRaw: "HTTP", wantHTTP: false},
		{name: "garbage is stdio", env: map[string]string{EnvTransportType: "sse"}, wantRaw: "sse", wantHTTP: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			setEnv(t, tt.env)
			cfg := mustLoad(t, "1.0.0")
			if cfg.TransportType != tt.wantRaw || cfg.HTTPMode != tt.wantHTTP {
				t.Errorf("TransportType/HTTPMode = %q/%v, want %q/%v",
					cfg.TransportType, cfg.HTTPMode, tt.wantRaw, tt.wantHTTP)
			}
		})
	}
}

func TestLoadPortAndHost(t *testing.T) {
	tests := []struct {
		name     string
		env      map[string]string
		wantPort int
		wantHost string
	}{
		{name: "defaults", env: nil, wantPort: 3000, wantHost: "127.0.0.1"},
		{name: "numeric port", env: map[string]string{EnvPort: "8080"}, wantPort: 8080, wantHost: "127.0.0.1"},
		// Digits are consumed up to the first non-digit.
		{name: "numeric prefix", env: map[string]string{EnvPort: "8080abc"}, wantPort: 8080, wantHost: "127.0.0.1"},
		{name: "whitespace trimmed", env: map[string]string{EnvPort: " 9090 "}, wantPort: 9090, wantHost: "127.0.0.1"},
		// With no leading digits, parsing falls back to 3000.
		{name: "non-numeric falls back", env: map[string]string{EnvPort: "abc"}, wantPort: 3000, wantHost: "127.0.0.1"},
		{name: "set-but-empty falls back", env: map[string]string{EnvPort: ""}, wantPort: 3000, wantHost: "127.0.0.1"},
		{name: "custom host", env: map[string]string{EnvHost: "0.0.0.0"}, wantPort: 3000, wantHost: "0.0.0.0"},
		// set-but-empty HOST stays empty (not defaulted).
		{name: "set-but-empty host stays empty", env: map[string]string{EnvHost: ""}, wantPort: 3000, wantHost: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			setEnv(t, tt.env)
			cfg := mustLoad(t, "1.0.0")
			if cfg.Port != tt.wantPort || cfg.Host != tt.wantHost {
				t.Errorf("Port/Host = %d/%q, want %d/%q", cfg.Port, cfg.Host, tt.wantPort, tt.wantHost)
			}
		})
	}
}

func TestLoadOAuthGate(t *testing.T) {
	t.Run("enabled only on exact true", func(t *testing.T) {
		for value, want := range map[string]bool{"true": true, "TRUE": false, "1": false, "yes": false, "": false} {
			clearEnv(t)
			setEnv(t, map[string]string{EnvOAuthEnabled: value})
			if cfg := mustLoad(t, "1.0.0"); cfg.OAuthEnabled != want {
				t.Errorf("OAUTH_ENABLED=%q: OAuthEnabled = %v, want %v", value, cfg.OAuthEnabled, want)
			}
		}
	})

	t.Run("provided token used verbatim", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvOAuthToken: "my-secret-token"})
		cfg := mustLoad(t, "1.0.0")
		if cfg.OAuthToken != "my-secret-token" || cfg.OAuthTokenGenerated {
			t.Errorf("OAuthToken/Generated = %q/%v, want my-secret-token/false", cfg.OAuthToken, cfg.OAuthTokenGenerated)
		}
	})

	t.Run("set-but-empty token is kept, not regenerated", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvOAuthToken: ""})
		cfg := mustLoad(t, "1.0.0")
		if cfg.OAuthToken != "" || cfg.OAuthTokenGenerated {
			t.Errorf("OAuthToken/Generated = %q/%v, want \"\"/false", cfg.OAuthToken, cfg.OAuthTokenGenerated)
		}
	})

	t.Run("unset token is generated regardless of gate state", func(t *testing.T) {
		clearEnv(t)
		cfg := mustLoad(t, "1.0.0")
		if !cfg.OAuthTokenGenerated {
			t.Fatal("OAuthTokenGenerated = false, want true")
		}
		raw, err := hex.DecodeString(cfg.OAuthToken)
		if err != nil || len(raw) != 32 {
			t.Errorf("OAuthToken = %q (decode err %v), want 64 hex chars / 32 bytes", cfg.OAuthToken, err)
		}
		if cfg.OAuthToken != strings.ToLower(cfg.OAuthToken) {
			t.Errorf("OAuthToken = %q, want lowercase hex", cfg.OAuthToken)
		}
		other := mustLoad(t, "1.0.0")
		if other.OAuthToken == cfg.OAuthToken {
			t.Error("two Loads generated the same token; want random tokens")
		}
	})
}

func TestLoadWriteCreds(t *testing.T) {
	tests := []struct {
		name           string
		env            map[string]string
		wantConfigured bool
		wantUser       string
	}{
		{name: "both set", env: map[string]string{EnvUsername: "evan", EnvPassword: "hunter2"}, wantConfigured: true, wantUser: "evan"},
		{name: "only username", env: map[string]string{EnvUsername: "evan"}, wantConfigured: false, wantUser: "evan"},
		{name: "only password", env: map[string]string{EnvPassword: "hunter2"}, wantConfigured: false, wantUser: ""},
		{name: "unset", env: nil, wantConfigured: false, wantUser: ""},
		// Presence check, not truthiness: set-but-empty still counts (the
		// layer-1 gate checks for presence, not non-emptiness).
		{name: "both set-but-empty count as configured", env: map[string]string{EnvUsername: "", EnvPassword: ""}, wantConfigured: true, wantUser: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			setEnv(t, tt.env)
			cfg := mustLoad(t, "1.0.0")
			if cfg.WriteCredsConfigured != tt.wantConfigured {
				t.Errorf("WriteCredsConfigured = %v, want %v", cfg.WriteCredsConfigured, tt.wantConfigured)
			}
			if cfg.Username != tt.wantUser {
				t.Errorf("Username = %q, want %q", cfg.Username, tt.wantUser)
			}
		})
	}
}

func TestLoadUserAgentWiring(t *testing.T) {
	t.Run("custom agent used verbatim even when invalid", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvUserAgent: "My Custom Agent 1.0"})
		if cfg := mustLoad(t, "1.0.0"); cfg.UserAgent != "My Custom Agent 1.0" {
			t.Errorf("UserAgent = %q, want the custom value verbatim", cfg.UserAgent)
		}
	})
	t.Run("username personalizes the auto agent", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvUsername: "evan", EnvPassword: "pw"})
		want := "go:reddit-mcp-go:9.9.9 (by /u/evan)"
		if cfg := mustLoad(t, "9.9.9"); cfg.UserAgent != want {
			t.Errorf("UserAgent = %q, want %q", cfg.UserAgent, want)
		}
	})
	t.Run("set-but-empty custom agent falls through", func(t *testing.T) {
		clearEnv(t)
		setEnv(t, map[string]string{EnvUserAgent: ""})
		want := "go:reddit-mcp-go:1.0.0 (by /u/anonymous)"
		if cfg := mustLoad(t, "1.0.0"); cfg.UserAgent != want {
			t.Errorf("UserAgent = %q, want %q", cfg.UserAgent, want)
		}
	})
}

func TestBuildUserAgent(t *testing.T) {
	t.Run("valid custom agent: verbatim, no warnings", func(t *testing.T) {
		var got string
		stderr := captureStderr(t, func() {
			got = BuildUserAgent("script:my-bot:2.0.1 (by /u/evan)", "evan", "1.0.0")
		})
		if got != "script:my-bot:2.0.1 (by /u/evan)" {
			t.Errorf("agent = %q, want input verbatim", got)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want no output for a valid agent", stderr)
		}
	})

	t.Run("invalid custom agent without username: verbatim + three warnings", func(t *testing.T) {
		var got string
		stderr := captureStderr(t, func() {
			got = BuildUserAgent("Mozilla/5.0", "", "1.0.0")
		})
		if got != "Mozilla/5.0" {
			t.Errorf("agent = %q, want input verbatim (warning is non-fatal)", got)
		}
		want := "[Warning] User-Agent does not follow Reddit's recommended format\n" +
			"[Warning] Recommended: 'platform:app_id:version (by /u/username)'\n" +
			"[Warning] Non-standard User-Agents may increase ban risk\n"
		if stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})

	t.Run("invalid custom agent with username: fourth Consider-using line", func(t *testing.T) {
		stderr := captureStderr(t, func() {
			BuildUserAgent("Mozilla/5.0", "evan", "1.4.8")
		})
		want := "[Warning] User-Agent does not follow Reddit's recommended format\n" +
			"[Warning] Recommended: 'platform:app_id:version (by /u/username)'\n" +
			"[Warning] Non-standard User-Agents may increase ban risk\n" +
			"[Warning] Consider using: 'go:reddit-mcp-go:1.4.8 (by /u/evan)'\n"
		if stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})

	t.Run("auto-generated with username", func(t *testing.T) {
		var got string
		stderr := captureStderr(t, func() {
			got = BuildUserAgent("", "evan", "1.4.8")
		})
		want := "go:reddit-mcp-go:1.4.8 (by /u/evan)"
		if got != want {
			t.Errorf("agent = %q, want %q", got, want)
		}
		if wantLog := "[Setup] Auto-generated User-Agent: " + want + "\n"; stderr != wantLog {
			t.Errorf("stderr = %q, want %q", stderr, wantLog)
		}
	})

	t.Run("anonymous fallback", func(t *testing.T) {
		var got string
		stderr := captureStderr(t, func() {
			got = BuildUserAgent("", "", "1.4.8")
		})
		want := "go:reddit-mcp-go:1.4.8 (by /u/anonymous)"
		if got != want {
			t.Errorf("agent = %q, want %q", got, want)
		}
		wantLog := "[Setup] No REDDIT_USERNAME set — using anonymous User-Agent. Set REDDIT_USERNAME for a personalized agent.\n"
		if stderr != wantLog {
			t.Errorf("stderr = %q, want %q", stderr, wantLog)
		}
	})

	t.Run("auto-generated agent passes the recommended-format regex", func(t *testing.T) {
		agent := captureQuietAgent(t, "", "evan", "1.4.8")
		stderr := captureStderr(t, func() { BuildUserAgent(agent, "evan", "1.4.8") })
		if stderr != "" {
			t.Errorf("auto-generated agent %q failed its own validation: %q", agent, stderr)
		}
	})
}

// captureQuietAgent calls BuildUserAgent with stderr suppressed.
func captureQuietAgent(t *testing.T, custom, username, version string) string {
	t.Helper()
	var agent string
	captureStderr(t, func() { agent = BuildUserAgent(custom, username, version) })
	return agent
}

func TestUserAgentFormatRegex(t *testing.T) {
	tests := []struct {
		agent string
		valid bool
	}{
		{"go:reddit-mcp-go:1.4.8 (by /u/evan)", true},
		{"node:example-app:1.4.8 (by /u/spez)", true},
		{"my-platform:my_app:1.0 (by /u/bob_2)", true},
		{"a:b:1 (by /u/x)", true},
		{"Mozilla/5.0", false},
		{"go:app:v1.0 (by /u/evan)", false},      // version must be digits/dots
		{"go:app:1.0 (by u/evan)", false},        // missing /u/ slash
		{"go:app:1.0 (by /u/evan name)", false},  // space in username
		{" go:app:1.0 (by /u/evan)", false},      // anchored: leading space
		{"go:app:1.0 (by /u/evan) ", false},      // anchored: trailing space
		{"go.app:app:1.0 (by /u/evan)", false},   // dot not allowed in platform
		{"go:app:1.0 (by /u/evan) extra", false}, // trailing junk
		{"go:app:1.0(by /u/evan)", false},        // missing space before (by
		{"go:app:1.2.3.4 (by /u/under_score)", true},
	}
	for _, tt := range tests {
		t.Run(tt.agent, func(t *testing.T) {
			// The regex is observable via the warning side channel: a valid
			// custom agent produces no stderr output, an invalid one warns.
			stderr := captureStderr(t, func() { BuildUserAgent(tt.agent, "", "1.0.0") })
			gotValid := stderr == ""
			if gotValid != tt.valid {
				t.Errorf("agent %q: valid = %v, want %v (stderr %q)", tt.agent, gotValid, tt.valid, stderr)
			}
		})
	}
}

func TestBuildSafeModeConfig(t *testing.T) {
	tests := []struct {
		mode SafeModeLevel
		want SafeModeConfig
	}{
		{SafeModeOff, SafeModeConfig{Enabled: false, Mode: SafeModeOff, WriteDelay: 0, DuplicateCheck: false, MaxRecentHashes: 10}},
		{SafeModeStandard, SafeModeConfig{Enabled: true, Mode: SafeModeStandard, WriteDelay: 2 * time.Second, DuplicateCheck: true, MaxRecentHashes: 10}},
		{SafeModeStrict, SafeModeConfig{Enabled: true, Mode: SafeModeStrict, WriteDelay: 5 * time.Second, DuplicateCheck: true, MaxRecentHashes: 20}},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			if got := BuildSafeModeConfig(tt.mode); got != tt.want {
				t.Errorf("BuildSafeModeConfig(%q) = %+v, want %+v", tt.mode, got, tt.want)
			}
		})
	}
}

func TestGenerateOAuthToken(t *testing.T) {
	a := GenerateOAuthToken()
	b := GenerateOAuthToken()
	if len(a) != 64 {
		t.Errorf("token length = %d, want 64", len(a))
	}
	raw, err := hex.DecodeString(a)
	if err != nil || len(raw) != 32 {
		t.Errorf("token %q is not 32 bytes of hex (err %v)", a, err)
	}
	if a != strings.ToLower(a) {
		t.Errorf("token %q is not lowercase hex", a)
	}
	if a == b {
		t.Error("two generated tokens are identical; want cryptographically random")
	}
}
