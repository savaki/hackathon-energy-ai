package all_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/registry"
	"github.com/matt/energy-crawler/internal/sources/all"
	"github.com/matt/energy-crawler/internal/sources/conferences"
	"github.com/matt/energy-crawler/internal/sources/counties"
	"github.com/matt/energy-crawler/internal/sources/eia"
	"github.com/matt/energy-crawler/internal/sources/ercot"
	"github.com/matt/energy-crawler/internal/sources/ferc"
	"github.com/matt/energy-crawler/internal/sources/municipal"
	"github.com/matt/energy-crawler/internal/sources/oempress"
	"github.com/matt/energy-crawler/internal/sources/puct"
	"github.com/matt/energy-crawler/internal/sources/rrc"
	"github.com/matt/energy-crawler/internal/sources/sec"
	"github.com/matt/energy-crawler/internal/sources/tceq"
	"github.com/matt/energy-crawler/internal/sources/txcomptroller"
)

// wantNames is the full source inventory, written out rather than derived so
// that dropping a crawler from the wiring fails a test instead of quietly
// shrinking the fleet.
var wantNames = []string{
	conferences.ClarionName, // "conferences.clarion"
	conferences.DCWName,     // "conferences.dcw"
	conferences.GastechName, // "conferences.gastech"
	counties.NameLegistar,   // "counties.legistar"
	eia.Source,              // "eia.860m"
	ercot.Source,            // "ercot.gis"
	ercot.MORASource,        // "ercot.mora"
	ferc.Source,             // "ferc"
	municipal.SocrataName,   // "municipal.socrata"
	oempress.Name,           // "oempress"
	puct.NameDaily,          // "puct.daily"
	puct.NameDocket,         // "puct.docket"
	rrc.PermitsName,         // "rrc.permits"
	rrc.PipelinesName,       // "rrc.pipelines"
	sec.Source,              // "sec.fts"
	tceq.NSRName,            // "tceq.nsr"
	tceq.PermitSearchName,   // "tceq.permitsearch"
	txcomptroller.Source,    // "txcomptroller"
}

func TestNew_registersEverySourceExactlyOnce(t *testing.T) {
	t.Parallel()

	reg, err := all.New(all.Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	want := slices.Clone(wantNames)
	slices.Sort(want)
	if got := reg.Names(); !slices.Equal(got, want) {
		t.Errorf("Names() = %q, want %q", got, want)
	}
	if got, wantLen := reg.Len(), len(want); got != wantLen {
		t.Errorf("Len() = %d, want %d", got, wantLen)
	}
}

func TestNew_everyRegisteredCrawlerAnswersUnderItsOwnName(t *testing.T) {
	t.Parallel()

	reg, err := all.New(all.Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, name := range reg.Names() {
		c, ok := reg.Get(name)
		if !ok {
			t.Fatalf("Get(%q) = not found, but Names() listed it", name)
		}
		if c.Name() != name {
			t.Errorf("Get(%q).Name() = %q; a crawler registered under a name it does not answer to "+
				"would make every job for it undeliverable", name, c.Name())
		}
	}
}

func TestNew_everySourceProducesAtLeastOneSeed(t *testing.T) {
	t.Parallel()

	reg, err := all.New(all.Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, name := range reg.Names() {
		c, _ := reg.Get(name)
		if len(c.Seeds()) == 0 {
			t.Errorf("%s.Seeds() is empty; a source that seeds nothing can never be started "+
				"by `crawlctl seed`", name)
		}
	}
}

func TestDescribe_restrictionAndDefaultEnablementPerSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		wantRestricted bool
		wantEnabled    bool
		wantNote       bool
	}{
		// ERCOT is the deliberate exception: restricted endpoints, but the
		// default drop-directory ingest contacts no ERCOT host.
		{name: ercot.Source, wantRestricted: true, wantEnabled: true, wantNote: true},
		// The NSR host is a blanket Disallow with no alternative path.
		{name: tceq.NSRName, wantRestricted: true, wantEnabled: false, wantNote: true},

		// schedule.dcwpower.com names ClaudeBot and seven other AI crawlers
		// individually. Excluded, and unlike the two above there is no
		// override at all.
		{name: conferences.DCWName, wantRestricted: true, wantEnabled: false, wantNote: true},

		{name: conferences.ClarionName, wantRestricted: false, wantEnabled: true},
		{name: conferences.GastechName, wantRestricted: false, wantEnabled: true},
		{name: counties.NameLegistar, wantRestricted: false, wantEnabled: true},
		{name: eia.Source, wantRestricted: false, wantEnabled: true},
		{name: ercot.MORASource, wantRestricted: false, wantEnabled: true},
		{name: municipal.SocrataName, wantRestricted: false, wantEnabled: true},
		{name: oempress.Name, wantRestricted: false, wantEnabled: true},
		{name: sec.Source, wantRestricted: false, wantEnabled: true},
		{name: ferc.Source, wantRestricted: false, wantEnabled: true},
		{name: puct.NameDaily, wantRestricted: false, wantEnabled: true},
		{name: puct.NameDocket, wantRestricted: false, wantEnabled: true},
		{name: rrc.PermitsName, wantRestricted: false, wantEnabled: true},
		{name: rrc.PipelinesName, wantRestricted: false, wantEnabled: true},
		{name: tceq.PermitSearchName, wantRestricted: false, wantEnabled: true},
		{name: txcomptroller.Source, wantRestricted: false, wantEnabled: true},
	}

	reg, err := all.New(all.Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, ok := reg.Get(tt.name)
			if !ok {
				t.Fatalf("source %q is not registered", tt.name)
			}
			d := all.Describe(c)
			if d.Name != tt.name {
				t.Errorf("Name = %q, want %q", d.Name, tt.name)
			}
			if d.Restricted != tt.wantRestricted {
				t.Errorf("Restricted = %v, want %v", d.Restricted, tt.wantRestricted)
			}
			if d.DefaultEnabled != tt.wantEnabled {
				t.Errorf("DefaultEnabled = %v, want %v", d.DefaultEnabled, tt.wantEnabled)
			}
			if gotNote := d.Note != ""; gotNote != tt.wantNote {
				t.Errorf("Note present = %v (%q), want present = %v", gotNote, d.Note, tt.wantNote)
			}
			if all.IsRobotsRestricted(c) != tt.wantRestricted {
				t.Errorf("IsRobotsRestricted = %v, want %v", all.IsRobotsRestricted(c), tt.wantRestricted)
			}
		})
	}
}

// The single most important invariant in this package: the only sources
// excluded from a default run are the ones with no compliant path, and every
// exclusion carries a note saying why.
func TestDescriptors_onlyUnservableSourcesAreExcludedFromDefaultRuns(t *testing.T) {
	t.Parallel()

	reg, err := all.New(all.Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var disabled []string
	for _, d := range all.Descriptors(reg) {
		if !d.DefaultEnabled {
			disabled = append(disabled, d.Name)
			if d.Note == "" {
				t.Errorf("%s is excluded from default runs with no note; a silent exclusion is "+
					"indistinguishable from a source nobody thought of", d.Name)
			}
		}
	}
	if want := []string{conferences.DCWName, tceq.NSRName}; !slices.Equal(disabled, want) {
		t.Errorf("default-disabled sources = %q, want %q", disabled, want)
	}
}

func TestDescriptors_isSortedAndCoversEveryRegisteredSource(t *testing.T) {
	t.Parallel()

	reg, err := all.New(all.Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ds := all.Descriptors(reg)
	got := make([]string, len(ds))
	for i, d := range ds {
		got[i] = d.Name
	}
	if !slices.IsSorted(got) {
		t.Errorf("Descriptors order = %q, want lexically sorted so CLI output is stable", got)
	}
	if !slices.Equal(got, reg.Names()) {
		t.Errorf("Descriptors names = %q, want %q", got, reg.Names())
	}
}

// unrestrictedCrawler implements core.Crawler but not all.RobotsReporter, which
// is the shape of most sources and must not be mistaken for restricted.
type unrestrictedCrawler struct{}

func (unrestrictedCrawler) Name() string      { return "fake.unrestricted" }
func (unrestrictedCrawler) Seeds() []core.Job { return nil }
func (unrestrictedCrawler) Handle(context.Context, core.Job, core.Deps) (core.Result, error) {
	return core.Result{}, nil
}

// declaringCrawler implements the optional interface and answers false, which
// must be distinguishable from not implementing it at all only in intent, not
// in outcome.
type declaringCrawler struct{ restricted bool }

func (declaringCrawler) Name() string             { return "fake.declaring" }
func (declaringCrawler) Seeds() []core.Job        { return nil }
func (c declaringCrawler) RobotsRestricted() bool { return c.restricted }
func (declaringCrawler) Handle(context.Context, core.Job, core.Deps) (core.Result, error) {
	return core.Result{}, nil
}

func TestIsRobotsRestricted_optionalInterface(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		crawler core.Crawler
		want    bool
	}{
		{"not implemented means unrestricted", unrestrictedCrawler{}, false},
		{"implemented and false", declaringCrawler{restricted: false}, false},
		{"implemented and true", declaringCrawler{restricted: true}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := all.IsRobotsRestricted(tt.crawler); got != tt.want {
				t.Errorf("IsRobotsRestricted = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDescribe_unknownCrawlerFallsBackToItsOwnDeclaration(t *testing.T) {
	t.Parallel()

	d := all.Describe(declaringCrawler{restricted: true})
	if !d.Restricted || d.DefaultEnabled {
		t.Errorf("Describe(restricted) = %+v; a source that declares a restriction and is not a "+
			"known exception must be excluded from default runs", d)
	}
	d = all.Describe(unrestrictedCrawler{})
	if d.Restricted || !d.DefaultEnabled {
		t.Errorf("Describe(unrestricted) = %+v, want enabled and unrestricted", d)
	}
}

func TestRegister_nilRegistryIsAnErrorNotAPanic(t *testing.T) {
	t.Parallel()

	if err := all.Register(nil, all.Config{}); err == nil {
		t.Fatal("Register(nil) = nil, want an error")
	}
}

func TestRegister_populatesACallerSuppliedRegistry(t *testing.T) {
	t.Parallel()

	reg := registry.New()
	if err := all.Register(reg, all.Config{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if reg.Len() != len(wantNames) {
		t.Errorf("Len() = %d, want %d", reg.Len(), len(wantNames))
	}
}

// A rejected configuration must leave the registry untouched. A half-populated
// registry is worse than none: the CLI would report a plausible-looking source
// list that silently omits whatever came after the failure.
func TestRegister_invalidConfigRegistersNothing(t *testing.T) {
	t.Parallel()

	reg := registry.New()
	err := all.Register(reg, all.Config{AllowRobotsDisallowed: []string{"nope"}})
	if err == nil {
		t.Fatal("Register with an invalid config = nil, want an error")
	}
	if reg.Len() != 0 {
		t.Errorf("Len() = %d after a rejected Register, want 0 (registration must be all-or-nothing)", reg.Len())
	}
}

func TestConfig_allowRobotsDisallowedRejectsUnknownAndUnrestrictedSources(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     all.Config
		wantErr bool
		errHas  string
	}{
		{name: "zero value is valid", cfg: all.Config{}},
		{
			name: "ercot may be overridden",
			cfg:  all.Config{AllowRobotsDisallowed: []string{ercot.Source}},
		},
		{
			name: "tceq nsr may be overridden",
			cfg:  all.Config{AllowRobotsDisallowed: []string{tceq.NSRName}},
		},
		{
			name:    "an unrestricted source may not",
			cfg:     all.Config{AllowRobotsDisallowed: []string{puct.NameDaily}},
			wantErr: true,
			errHas:  "not an overridable robots-restricted source",
		},
		{
			name:    "an unknown source may not",
			cfg:     all.Config{AllowRobotsDisallowed: []string{"nope"}},
			wantErr: true,
			errHas:  "not an overridable robots-restricted source",
		},
		{
			name:    "an empty name is rejected",
			cfg:     all.Config{AllowRobotsDisallowed: []string{""}},
			wantErr: true,
			errHas:  "empty source name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := all.New(tt.cfg)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("New(%+v) = nil error, want one", tt.cfg)
				}
				if !strings.Contains(err.Error(), tt.errHas) {
					t.Errorf("error = %q, want it to mention %q", err, tt.errHas)
				}
				return
			}
			if err != nil {
				t.Fatalf("New(%+v) = %v, want nil", tt.cfg, err)
			}
		})
	}
}

// Overriding ERCOT's exclusion must switch it to network ingest. The crawler
// refuses that combination at construction unless the override is set, so a
// successful New here is proof the override reached the constructor.
func TestConfig_ercotOverrideSelectsNetworkIngest(t *testing.T) {
	t.Parallel()

	reg, err := all.New(all.Config{AllowRobotsDisallowed: []string{ercot.Source}})
	if err != nil {
		t.Fatalf("New with ERCOT override: %v", err)
	}
	c, ok := reg.Get(ercot.Source)
	if !ok {
		t.Fatal("ercot is not registered")
	}
	// The declaration describes ERCOT's robots.txt, not the configuration, so
	// it stays true even with the override in place.
	if !all.IsRobotsRestricted(c) {
		t.Error("IsRobotsRestricted = false after an override; the publisher's posture has not changed")
	}
}

func TestNew_ercotDropDirIsConfigurable(t *testing.T) {
	t.Parallel()

	// A drop directory that does not exist is a runtime error at discovery,
	// never a construction error, so this only proves the field is accepted.
	if _, err := all.New(all.Config{ERCOTDropDir: t.TempDir()}); err != nil {
		t.Fatalf("New with a custom ERCOT drop dir: %v", err)
	}
}

func TestSanctionedAutomationNote_isNonEmpty(t *testing.T) {
	t.Parallel()

	if all.SanctionedAutomationNote == "" {
		t.Error("SanctionedAutomationNote is empty; crawlctl help text depends on it")
	}
}
