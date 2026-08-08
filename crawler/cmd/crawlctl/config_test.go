package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/sources/all"
	"github.com/matt/energy-crawler/internal/sources/ercot"
)

func TestParseLogLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in      string
		want    slog.Level
		wantErr bool
	}{
		{in: "debug", want: slog.LevelDebug},
		{in: "info", want: slog.LevelInfo},
		{in: "", want: slog.LevelInfo},
		{in: "WARN", want: slog.LevelWarn},
		{in: "warning", want: slog.LevelWarn},
		{in: " error ", want: slog.LevelError},
		{in: "trace", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := parseLogLevel(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseLogLevel(%q) = %v, want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseLogLevel(%q): %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("parseLogLevel(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestGlobalConfig_validateReportsEveryProblemAtOnce(t *testing.T) {
	t.Parallel()

	c := &globalConfig{Backend: "azure", LogLevel: "shout"}
	err := c.validate()
	if err == nil {
		t.Fatal("validate = nil, want an error")
	}
	// Reporting one problem per invocation turns two mistakes into two rounds
	// of trial and error.
	if !strings.Contains(err.Error(), "--backend") || !strings.Contains(err.Error(), "--log-level") {
		t.Errorf("error = %q, want both problems named", err)
	}
}

func TestResolveUserAgent_precedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		flag     string
		env      map[string]string
		want     string
		wantWarn bool
		warnHas  string
	}{
		{
			name: "the flag wins",
			flag: "Mine/1.0 (contact: a@example.com)",
			env:  map[string]string{envUserAgent: "Env/1.0 (contact: b@example.com)"},
			want: "Mine/1.0 (contact: a@example.com)",
		},
		{
			name: "USER_AGENT is next",
			env:  map[string]string{envUserAgent: "Env/1.0 (contact: b@example.com)"},
			want: "Env/1.0 (contact: b@example.com)",
		},
		{
			name: "built from CONTACT_EMAIL",
			env:  map[string]string{envContactEmail: "ops@example.com"},
			want: "EnergyDataCrawler/1.0 (+" + defaultContactURL + "; contact: ops@example.com)",
		},
		{
			name: "CONTACT_URL is honoured",
			env:  map[string]string{envContactEmail: "ops@example.com", envContactURL: "https://example.com"},
			want: "EnergyDataCrawler/1.0 (+https://example.com; contact: ops@example.com)",
		},
		{
			name:     "nothing configured falls back and warns",
			want:     fetch.DefaultUserAgent,
			wantWarn: true,
			warnHas:  ".invalid",
		},
		{
			name:     "an explicit .invalid address still warns",
			flag:     "Mine/1.0 (contact: nobody@example.invalid)",
			want:     "Mine/1.0 (contact: nobody@example.invalid)",
			wantWarn: true,
			warnHas:  ".invalid",
		},
		{
			name:     "a User-Agent with no contact at all warns",
			flag:     "Mine/1.0",
			want:     "Mine/1.0",
			wantWarn: true,
			warnHas:  "no contact address",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a := &app{
				env:    env{getenv: func(k string) string { return tt.env[k] }},
				global: &globalConfig{UserAgent: tt.flag},
			}
			got, warn := a.resolveUserAgent()
			if got != tt.want {
				t.Errorf("agent = %q, want %q", got, tt.want)
			}
			if (warn != "") != tt.wantWarn {
				t.Errorf("warning = %q, want present = %v", warn, tt.wantWarn)
			}
			if tt.wantWarn && !strings.Contains(warn, tt.warnHas) {
				t.Errorf("warning = %q, want it to mention %q", warn, tt.warnHas)
			}
		})
	}
}

func TestWarnAboutUserAgent_printsOnlyWhenThereIsAProblem(t *testing.T) {
	t.Parallel()

	var quiet bytes.Buffer
	good := &app{
		env:    env{stderr: &quiet, getenv: func(string) string { return "" }},
		global: &globalConfig{UserAgent: "Mine/1.0 (contact: ops@example.com)"},
	}
	good.warnAboutUserAgent()
	if quiet.Len() != 0 {
		t.Errorf("a valid contact address produced a warning: %q", quiet.String())
	}

	var loud bytes.Buffer
	bad := &app{
		env:    env{stderr: &loud, getenv: func(string) string { return "" }},
		global: &globalConfig{},
	}
	bad.warnAboutUserAgent()
	if !strings.Contains(loud.String(), ".invalid") {
		t.Errorf("the placeholder contact address produced no warning: %q", loud.String())
	}
}

func TestDropDir_flagBeatsEnvironmentBeatsDefault(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		flag string
		env  string
		want string
	}{
		{name: "default", flag: ercot.DefaultDropDir, want: ercot.DefaultDropDir},
		{name: "environment", flag: ercot.DefaultDropDir, env: "/tmp/env-drop", want: "/tmp/env-drop"},
		{name: "flag wins", flag: "/tmp/flag-drop", env: "/tmp/env-drop", want: "/tmp/flag-drop"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a := &app{
				env: env{getenv: func(k string) string {
					if k == envDropDir {
						return tt.env
					}
					return ""
				}},
				global: &globalConfig{DropDir: tt.flag},
			}
			if got := a.dropDir(); got != tt.want {
				t.Errorf("dropDir() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRegistryConfig_carriesTheDropDirAndFERCKey(t *testing.T) {
	t.Parallel()

	a := &app{
		env: env{getenv: func(k string) string {
			if k == all.EnvFERCAPIKey {
				return "secret-key"
			}
			return ""
		}},
		global: &globalConfig{DropDir: "/tmp/drop"},
	}
	cfg := a.registryConfig()
	if cfg.ERCOTDropDir != "/tmp/drop" {
		t.Errorf("ERCOTDropDir = %q, want /tmp/drop", cfg.ERCOTDropDir)
	}
	if cfg.FERCAPIKey != "secret-key" {
		t.Errorf("FERCAPIKey = %q, want the value from %s", cfg.FERCAPIKey, all.EnvFERCAPIKey)
	}
	// The CLI must not be able to override a publisher's robots exclusion.
	if len(cfg.AllowRobotsDisallowed) != 0 {
		t.Errorf("AllowRobotsDisallowed = %q; no crawlctl flag may set it", cfg.AllowRobotsDisallowed)
	}
}

func TestWrap_breaksProseWithoutLosingWords(t *testing.T) {
	t.Parallel()

	const text = "the quick brown fox jumps over the lazy dog"
	lines := wrap(text, 15, "  ")
	if len(lines) < 2 {
		t.Fatalf("wrap produced %d line(s), want it to break", len(lines))
	}
	var got []string
	for _, l := range lines {
		if !strings.HasPrefix(l, "  ") {
			t.Errorf("line %q is not indented", l)
		}
		got = append(got, strings.TrimSpace(l))
	}
	if strings.Join(got, " ") != text {
		t.Errorf("wrap lost or reordered words: %q", strings.Join(got, " "))
	}
	if wrap("   ", 10, "") != nil {
		t.Error("wrap of blank text should produce no lines")
	}
}

func TestSplitRecordKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		key             string
		source, dataset string
		ok              bool
	}{
		{
			key:    "records/ercot/gis_change/dt=2026-08-01/part-0000.jsonl.gz",
			source: "ercot", dataset: "gis_change", ok: true,
		},
		{
			key:    "records/puct/daily_filing/dt=2026-01-02/part-0012.jsonl.gz",
			source: "puct", dataset: "daily_filing", ok: true,
		},
		{
			// A discriminated part — the layout every source emits now that a
			// partition can hold more than one writer's output. stats must
			// attribute it, not skip it.
			key:    "records/tceq/permitsearch/dt=2026-08-06/part-3d4074b06e17-0000.jsonl.gz",
			source: "tceq", dataset: "permitsearch", ok: true,
		},
		{key: "raw/ercot/gis/2026/08/01/abc-file.xlsx"},
		{key: "records/ercot/gis_change/part-0000.jsonl.gz"},
		{key: "records/ercot/gis_change/2026-08-01/part-0000.jsonl.gz"},
		{key: "records/ercot/gis_change/dt=2026-08-01/part-0000.json"},
		{key: "records//gis_change/dt=2026-08-01/part-0000.jsonl.gz"},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			t.Parallel()
			source, dataset, ok := splitRecordKey(tt.key)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if ok && (source != tt.source || dataset != tt.dataset) {
				t.Errorf("= %q/%q, want %q/%q", source, dataset, tt.source, tt.dataset)
			}
		})
	}
}

func TestIsText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body []byte
		want bool
	}{
		{name: "empty", body: nil, want: true},
		{name: "ascii", body: []byte("hello\nworld"), want: true},
		{name: "utf8", body: []byte("café — naïve"), want: true},
		{name: "nul byte", body: []byte{'a', 0, 'b'}},
		{name: "gzip header", body: []byte{0x1f, 0x8b, 0x08, 0x00}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isText(tt.body); got != tt.want {
				t.Errorf("isText = %v, want %v", got, tt.want)
			}
		})
	}
}
