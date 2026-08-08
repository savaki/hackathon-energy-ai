package main

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/matt/energy-crawler/internal/fetch"
)

// env turns a map into the getenv function LoadConfig takes. Injecting it keeps
// these tests parallel-safe: mutating the real process environment would make
// them order-dependent.
func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func validEnv() map[string]string {
	return map[string]string{
		EnvArtifactBucket: "energy-crawler-prod",
		EnvStateTable:     "energy-crawler-state",
		EnvQueueURL:       "https://sqs.us-east-1.amazonaws.com/123456789012/energy-crawler-ercot",
		EnvContactEmail:   "data@example.com",
	}
}

func TestLoadConfig_minimalValidEnvironment(t *testing.T) {
	t.Parallel()
	cfg, err := LoadConfig(env(validEnv()))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.ArtifactBucket != "energy-crawler-prod" || cfg.StateTable != "energy-crawler-state" {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.DeadlineMargin != DefaultDeadlineMargin {
		t.Fatalf("DeadlineMargin = %v, want %v", cfg.DeadlineMargin, DefaultDeadlineMargin)
	}
	if cfg.MaxRequeues != DefaultMaxRequeues {
		t.Fatalf("MaxRequeues = %d, want %d", cfg.MaxRequeues, DefaultMaxRequeues)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("LogLevel = %v, want info", cfg.LogLevel)
	}
	if !strings.Contains(cfg.UserAgent, "data@example.com") {
		t.Fatalf("UserAgent = %q, want it to carry the contact address", cfg.UserAgent)
	}
	if strings.Contains(cfg.UserAgent, ".invalid") {
		t.Fatalf("UserAgent = %q, want the placeholder domain gone", cfg.UserAgent)
	}
}

func TestLoadConfig_missingRequiredVariablesAreAllReportedAtOnce(t *testing.T) {
	t.Parallel()
	_, err := LoadConfig(env(map[string]string{}))
	if !errors.Is(err, ErrConfig) {
		t.Fatalf("LoadConfig error = %v, want ErrConfig", err)
	}
	// Reporting one problem per restart turns four missing variables into four
	// deploy cycles.
	for _, name := range []string{EnvArtifactBucket, EnvStateTable, EnvQueueURL, EnvContactEmail} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("error %q should name %s", err, name)
		}
	}
}

func TestLoadConfig_blankValuesCountAsMissing(t *testing.T) {
	t.Parallel()
	m := validEnv()
	m[EnvArtifactBucket] = "   "
	if _, err := LoadConfig(env(m)); !errors.Is(err, ErrConfig) {
		t.Fatalf("a whitespace-only bucket must be rejected, got %v", err)
	}
}

// Politeness is a legal posture here: shipping the placeholder contact would
// advertise an unreachable address to every government site we touch.
func TestLoadConfig_placeholderContactIsRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		mut  func(map[string]string)
	}{
		{"no contact at all", func(m map[string]string) { delete(m, EnvContactEmail) }},
		{"contact is not an address", func(m map[string]string) { m[EnvContactEmail] = "someone" }},
		{"contact on the .invalid TLD", func(m map[string]string) { m[EnvContactEmail] = "a@example.invalid" }},
		{"explicit UA carrying the placeholder", func(m map[string]string) {
			m[EnvUserAgent] = fetch.DefaultUserAgent
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := validEnv()
			tc.mut(m)
			if _, err := LoadConfig(env(m)); !errors.Is(err, ErrConfig) {
				t.Fatalf("LoadConfig should have refused: %v", err)
			}
		})
	}
}

func TestLoadConfig_explicitUserAgentWins(t *testing.T) {
	t.Parallel()
	m := validEnv()
	m[EnvUserAgent] = "AcmeEnergyBot/2.0 (+https://acme.example; data@acme.example)"
	cfg, err := LoadConfig(env(m))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.UserAgent != m[EnvUserAgent] {
		t.Fatalf("UserAgent = %q, want %q", cfg.UserAgent, m[EnvUserAgent])
	}
}

func TestLoadConfig_contactURLIsUsedWhenGiven(t *testing.T) {
	t.Parallel()
	m := validEnv()
	m[EnvContactURL] = "https://energy.example/crawler"
	cfg, err := LoadConfig(env(m))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !strings.Contains(cfg.UserAgent, "https://energy.example/crawler") {
		t.Fatalf("UserAgent = %q, want it to carry the contact URL", cfg.UserAgent)
	}
}

func TestLoadConfig_deadlineMargin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{"unset uses the default", "", DefaultDeadlineMargin, false},
		{"valid duration", "45s", 45 * time.Second, false},
		{"minutes", "2m", 2 * time.Minute, false},
		{"not a duration", "45", 0, true},
		{"zero is refused", "0s", 0, true},
		{"negative is refused", "-5s", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := validEnv()
			if tc.raw != "" {
				m[EnvDeadlineMargin] = tc.raw
			}
			cfg, err := LoadConfig(env(m))
			if tc.wantErr {
				if !errors.Is(err, ErrConfig) {
					t.Fatalf("LoadConfig(%q) = %v, want ErrConfig", tc.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig(%q): %v", tc.raw, err)
			}
			if cfg.DeadlineMargin != tc.want {
				t.Fatalf("DeadlineMargin = %v, want %v", cfg.DeadlineMargin, tc.want)
			}
		})
	}
}

func TestLoadConfig_maxRequeues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		want    int
		wantErr bool
	}{
		{"unset uses the default", "", DefaultMaxRequeues, false},
		{"zero disables re-enqueueing", "0", 0, false},
		{"explicit", "7", 7, false},
		{"not an integer", "lots", 0, true},
		{"negative", "-1", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := validEnv()
			if tc.raw != "" {
				m[EnvMaxRequeues] = tc.raw
			}
			cfg, err := LoadConfig(env(m))
			if tc.wantErr {
				if !errors.Is(err, ErrConfig) {
					t.Fatalf("LoadConfig(%q) = %v, want ErrConfig", tc.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig(%q): %v", tc.raw, err)
			}
			if cfg.MaxRequeues != tc.want {
				t.Fatalf("MaxRequeues = %d, want %d", cfg.MaxRequeues, tc.want)
			}
		})
	}
}

func TestLoadConfig_logLevel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw     string
		want    slog.Level
		wantErr bool
	}{
		{"", slog.LevelInfo, false},
		{"debug", slog.LevelDebug, false},
		{"DEBUG", slog.LevelDebug, false},
		{"info", slog.LevelInfo, false},
		{"warn", slog.LevelWarn, false},
		{"warning", slog.LevelWarn, false},
		{"error", slog.LevelError, false},
		{"chatty", 0, true},
	}
	for _, tc := range tests {
		t.Run("level "+tc.raw, func(t *testing.T) {
			t.Parallel()
			m := validEnv()
			if tc.raw != "" {
				m[EnvLogLevel] = tc.raw
			}
			cfg, err := LoadConfig(env(m))
			if tc.wantErr {
				if !errors.Is(err, ErrConfig) {
					t.Fatalf("LoadConfig(%q) = %v, want ErrConfig", tc.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig(%q): %v", tc.raw, err)
			}
			if cfg.LogLevel != tc.want {
				t.Fatalf("LogLevel = %v, want %v", cfg.LogLevel, tc.want)
			}
		})
	}
}

func TestParseQueueRoutes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		want    map[string]string
		wantErr bool
	}{
		{name: "empty", raw: "", want: nil},
		{name: "whitespace", raw: "   ", want: nil},
		{
			name: "single",
			raw:  "ercot=https://sqs.example/ercot",
			want: map[string]string{"ercot": "https://sqs.example/ercot"},
		},
		{
			name: "several with spacing",
			raw:  " ercot=https://sqs.example/ercot , tceq.nsr=https://sqs.example/tceq ",
			want: map[string]string{"ercot": "https://sqs.example/ercot", "tceq.nsr": "https://sqs.example/tceq"},
		},
		{
			name: "trailing comma is tolerated",
			raw:  "ercot=https://sqs.example/ercot,",
			want: map[string]string{"ercot": "https://sqs.example/ercot"},
		},
		{
			name: "the same route twice is fine",
			raw:  "ercot=https://sqs.example/ercot,ercot=https://sqs.example/ercot",
			want: map[string]string{"ercot": "https://sqs.example/ercot"},
		},
		{name: "conflicting routes for one source", raw: "ercot=https://a,ercot=https://b", wantErr: true},
		{name: "no separator", raw: "ercot", wantErr: true},
		{name: "empty source", raw: "=https://a", wantErr: true},
		{name: "empty url", raw: "ercot=", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseQueueRoutes(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseQueueRoutes(%q) succeeded, want an error", tc.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseQueueRoutes(%q): %v", tc.raw, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestParseHostRates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		want    map[string]fetch.HostRate
		wantErr bool
	}{
		{name: "empty", raw: "", want: nil},
		{
			name: "rate only defaults the burst to one",
			raw:  "www.ercot.com=0.25",
			want: map[string]fetch.HostRate{"www.ercot.com": {RequestsPerSecond: 0.25, Burst: 1}},
		},
		{
			name: "rate and burst",
			raw:  "www.ercot.com=0.25:2",
			want: map[string]fetch.HostRate{"www.ercot.com": {RequestsPerSecond: 0.25, Burst: 2}},
		},
		{
			name: "host is lowercased so it matches the fetch client's key",
			raw:  "WWW.ERCOT.COM=1",
			want: map[string]fetch.HostRate{"www.ercot.com": {RequestsPerSecond: 1, Burst: 1}},
		},
		{
			name: "several",
			raw:  "a.example=1, b.example=2:3",
			want: map[string]fetch.HostRate{
				"a.example": {RequestsPerSecond: 1, Burst: 1},
				"b.example": {RequestsPerSecond: 2, Burst: 3},
			},
		},
		{name: "no separator", raw: "a.example", wantErr: true},
		{name: "empty host", raw: "=1", wantErr: true},
		{name: "rate is not a number", raw: "a.example=fast", wantErr: true},
		{name: "zero rate would stall the host forever", raw: "a.example=0", wantErr: true},
		{name: "negative rate", raw: "a.example=-1", wantErr: true},
		{name: "burst is not a number", raw: "a.example=1:many", wantErr: true},
		{name: "zero burst", raw: "a.example=1:0", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseHostRates(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseHostRates(%q) succeeded, want an error", tc.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseHostRates(%q): %v", tc.raw, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestLoadConfig_malformedListsAreReportedWithTheVariableName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{EnvQueueRoutes, EnvHostRates} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := validEnv()
			m[name] = "this is not a pair"
			_, err := LoadConfig(env(m))
			if !errors.Is(err, ErrConfig) {
				t.Fatalf("LoadConfig = %v, want ErrConfig", err)
			}
			if !strings.Contains(err.Error(), name) {
				t.Fatalf("error %q should name %s", err, name)
			}
		})
	}
}
