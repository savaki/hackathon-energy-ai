// Package all wires every implemented source crawler into a core.Registry.
//
// It exists so that cmd/crawlctl and cmd/lambda-worker cannot drift. Both call
// [Register], so a source added here reaches the local CLI and the deployed
// Lambda worker in the same commit, and "it works locally but the worker drops
// its jobs as an unknown source" stops being a possible outcome.
//
// No source package self-registers from an init function. That is deliberate
// and is stated in NOTES-ercot.md, NOTES-tx.md and NOTES-federal.md: several
// constructors take a compliance decision (ERCOT's ingest mode, TCEQ NSR's
// robots override) that must be visible at a call site rather than buried in a
// package side effect. This package is that call site.
//
// # Robots posture
//
// core.Crawler has no method for declaring that a publisher's robots.txt
// disallows the source's endpoints, and core is deliberately frozen. Sources
// that need to say so implement the optional [RobotsReporter] interface, which
// [IsRobotsRestricted] type-asserts. Whether a restricted source is excluded
// from a default run is a separate question answered by [Descriptor]: see
// [Describe] for the one deliberate exception.
package all

import (
	"fmt"
	"slices"
	"strings"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/registry"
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

// RobotsReporter is the optional interface a crawler implements to declare that
// the publisher's robots.txt disallows the endpoints it would otherwise fetch.
//
// It is defined here rather than in internal/core on purpose. core is the
// frozen contract between crawlers, adapters and workers; a compliance posture
// is wiring policy, and putting it in core would oblige every implementation to
// answer a question most of them have no opinion about. A crawler that does not
// implement this interface is treated as unrestricted, which is the correct
// default for the hosts in scope that serve no exclusion.
//
// Implementations must be constant, not derived from a live robots.txt fetch:
// the fetch layer re-checks robots.txt on every request regardless, and this
// answer has to be available before any network call is made.
type RobotsReporter interface {
	// RobotsRestricted reports whether the publisher disallows automated access
	// to this source's endpoints.
	RobotsRestricted() bool
}

// IsRobotsRestricted reports whether c declares itself robots-restricted.
//
// A crawler that does not implement [RobotsReporter] reports false, so adding
// the method to a source is opt-in and adding a source never silently gains a
// restriction it did not ask for.
func IsRobotsRestricted(c core.Crawler) bool {
	r, ok := c.(RobotsReporter)
	return ok && r.RobotsRestricted()
}

// Config configures the crawlers this package constructs.
//
// The zero value is the compliant production configuration: ERCOT ingests from
// its default local drop directory, no robots exclusion is overridden, and
// every other source uses its own documented defaults.
type Config struct {
	// ERCOTDropDir overrides ercot.DefaultDropDir ("./drop/ercot"), the
	// directory a human drops the monthly GIS workbook into. Empty means the
	// default.
	//
	// It sits outside ./data on purpose: ./data is what `aws s3 sync` uploads
	// to the artifact bucket, and operator inputs have no business there.
	ERCOTDropDir string

	// FERCAPIKey authenticates FERC bulk-data downloads. Empty means FERC
	// discovery still works — the catalog is open — and every fetch fails with
	// ferc.ErrAPIKeyRequired. Keys are free; see ferc.APIKeySignupURL.
	FERCAPIKey string

	// FERCDownloadPathTemplate overrides ferc.DefaultDownloadPathTemplate. The
	// default is a best guess that could not be confirmed without a key, so an
	// operator who has one can correct it in configuration rather than in code.
	FERCDownloadPathTemplate string

	// AllowRobotsDisallowed names sources whose publisher-declared exclusion
	// the operator has authorisation to override. It is the single greppable
	// call site docs/ARCHITECTURE.md requires.
	//
	// Setting it is a legal decision, not a convenience: every host affected
	// serves an explicit "Disallow" for our user-agent class, and the correct
	// way to clear one is written authorisation or a bulk-data agreement with
	// the publisher, not a flag. It is deliberately not exposed as a crawlctl
	// command-line flag — an override has to survive code review.
	//
	// Naming a source that is not robots-restricted is an error, so a stale
	// entry cannot linger unnoticed after a publisher relaxes its rules.
	AllowRobotsDisallowed []string
}

// allows reports whether cfg authorises overriding name's robots exclusion.
func (c Config) allows(name string) bool {
	return slices.Contains(c.AllowRobotsDisallowed, name)
}

// Descriptor is the wiring-level view of one registered crawler: what it is
// called, whether its publisher disallows it, and whether a default run
// includes it.
type Descriptor struct {
	// Name is the registry key, e.g. "ercot.gis".
	Name string `json:"name"`
	// Restricted reports the publisher's robots.txt posture, as declared by
	// the crawler through [RobotsReporter].
	Restricted bool `json:"robots_restricted"`
	// DefaultEnabled reports whether `crawlctl seed` and `crawlctl run`
	// include this source without an explicit opt-in.
	DefaultEnabled bool `json:"default_enabled"`
	// Note explains a posture that is not obvious from the two booleans. It is
	// meant to be printed, not parsed.
	Note string `json:"note,omitempty"`
}

// ercotNote explains the one case where Restricted and DefaultEnabled disagree.
const ercotNote = "robots-restricted endpoints, but the DEFAULT ingest mode is the local drop " +
	"directory " + ercot.DefaultDropDir + ", which contacts no ERCOT host and is therefore compliant. " +
	"Only the network fetch mode is gated, and it fails at construction without an explicit override."

// dcwNote explains why the Data Center World crawler is off by default. Unlike
// the other two restrictions this one is not overridable at all — see
// conferences.DCWConfig for the reasoning.
const dcwNote = conferences.DCWNote

// nsrNote explains why the NSR crawler is off by default.
const nsrNote = "www2.tceq.texas.gov serves \"User-agent: * / Disallow: /\", and this source has no " +
	"compliant alternative acquisition path. Excluded from default runs; a fetch refuses before any " +
	"request is made."

// Describe returns the wiring-level view of c.
//
// DefaultEnabled is derived from [IsRobotsRestricted] — a restricted source is
// excluded from default runs, as docs/ARCHITECTURE.md requires — with exactly
// one deliberate exception:
//
// ERCOT reports RobotsRestricted() == true unconditionally, because that
// describes ERCOT's robots.txt rather than this crawler's behaviour. Its
// default ingest mode is a local drop directory that contacts no ERCOT host, so
// excluding it from default runs would disable a compliant path for a
// restriction that path never triggers. It is therefore restricted AND enabled
// by default; its network mode remains gated inside the crawler, which refuses
// at construction rather than at first fetch.
func Describe(c core.Crawler) Descriptor {
	d := Descriptor{Name: c.Name(), Restricted: IsRobotsRestricted(c)}
	d.DefaultEnabled = !d.Restricted

	switch d.Name {
	case ercot.Source:
		d.DefaultEnabled = true
		d.Note = ercotNote
	case tceq.NSRName:
		d.Note = nsrNote
	case conferences.DCWName:
		d.Note = dcwNote
	}
	return d
}

// Descriptors returns a [Descriptor] for every crawler in reg, in reg.Names()
// order, which registry.Registry guarantees is lexical and therefore stable
// across runs.
func Descriptors(reg core.Registry) []Descriptor {
	names := reg.Names()
	out := make([]Descriptor, 0, len(names))
	for _, name := range names {
		c, ok := reg.Get(name)
		if !ok {
			// Only reachable if reg is mutated concurrently with this call,
			// which no caller does; skipping beats panicking on a report.
			continue
		}
		out = append(out, Describe(c))
	}
	return out
}

// New returns a fresh registry holding every implemented crawler.
//
//	reg, err := all.New(all.Config{})
//	if err != nil {
//	        return err
//	}
//	for _, d := range all.Descriptors(reg) {
//	        fmt.Println(d.Name, d.DefaultEnabled)
//	}
func New(cfg Config) (*registry.Registry, error) {
	reg := registry.New()
	if err := Register(reg, cfg); err != nil {
		return nil, err
	}
	return reg, nil
}

// Register constructs every implemented crawler and registers it in reg.
//
// It returns an error rather than panicking on a bad Config so that a
// misconfigured CLI invocation reports a message instead of a stack trace;
// registry.Register still panics on a duplicate name, which is a programming
// error in this file and nothing a caller can cause.
//
// Registration is not enablement. Every source is registered so that a worker
// can execute a job an operator deliberately enqueued for it; whether a default
// run seeds that source is [Descriptor.DefaultEnabled].
func Register(reg core.Registry, cfg Config) error {
	if reg == nil {
		return fmt.Errorf("sources/all: Register called with a nil registry")
	}

	crawlers, err := build(cfg)
	if err != nil {
		return err
	}
	for _, c := range crawlers {
		reg.Register(c)
	}
	return nil
}

// build constructs the crawlers without touching a registry, so that a
// configuration error is reported before anything is half-registered.
func build(cfg Config) ([]core.Crawler, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	// ERCOT: the compliant default is drop-directory ingest. Network mode is
	// only reachable through Config.AllowRobotsDisallowed and fails here, at
	// construction, rather than on the first fetch.
	ercotCfg := ercot.Config{DropDir: cfg.ERCOTDropDir}
	if cfg.allows(ercot.Source) {
		ercotCfg.Mode = ercot.IngestNetwork
		ercotCfg.AllowRobotsDisallowed = true
	}
	ercotCrawler, err := ercot.New(ercotCfg)
	if err != nil {
		return nil, fmt.Errorf("sources/all: construct %s: %w", ercot.Source, err)
	}

	// MORA is the one ERCOT report with a fully robots-compliant network path
	// (/gridinfo/resource and /files/docs are not disallowed), so unlike the
	// GIS crawler it takes no drop directory and no override.
	moraCrawler, err := ercot.NewMORA(ercot.MORAConfig{})
	if err != nil {
		return nil, fmt.Errorf("sources/all: construct %s: %w", ercot.MORASource, err)
	}

	return []core.Crawler{
		ercotCrawler,
		moraCrawler,
		conferences.NewClarion(conferences.ClarionConfig{}),
		conferences.NewDCW(conferences.DCWConfig{}),
		conferences.NewGastech(conferences.GastechConfig{}),
		counties.NewLegistar(counties.Config{}),
		eia.New(eia.Config{}),
		municipal.New(municipal.Config{}),
		oempress.New(oempress.Config{}),
		sec.New(sec.Config{}),
		ferc.New(ferc.Config{
			APIKey:               cfg.FERCAPIKey,
			DownloadPathTemplate: cfg.FERCDownloadPathTemplate,
		}),
		puct.NewDailyFilings(puct.DailyConfig{}),
		puct.NewDocket(puct.DocketConfig{}),
		rrc.NewPermits(rrc.PermitsConfig{}),
		rrc.NewPipelines(rrc.PipelinesConfig{}),
		tceq.NewNSR(tceq.NSRConfig{AllowRobotsDisallowed: cfg.allows(tceq.NSRName)}),
		tceq.NewPermitSearch(tceq.PermitSearchConfig{}),
		txcomptroller.New(txcomptroller.Config{}),
	}, nil
}

// validate rejects a Config that names a source which does not exist or is not
// robots-restricted, so an override cannot silently apply to nothing.
func (c Config) validate() error {
	var problems []string
	for _, name := range c.AllowRobotsDisallowed {
		switch name {
		case ercot.Source, tceq.NSRName:
			// The two restrictions an operator can hold authorisation to
			// override. conferences.dcw is deliberately NOT here: its
			// robots.txt names our crawler class individually rather than
			// serving a blanket "User-agent: *" rule, so there is no
			// bulk-data agreement that would make overriding it the same
			// kind of decision. Naming it is rejected below with everything
			// else.
		case "":
			problems = append(problems, "AllowRobotsDisallowed contains an empty source name")
		case conferences.DCWName:
			problems = append(problems, fmt.Sprintf(
				"AllowRobotsDisallowed names %q, whose exclusion is NOT overridable: %s",
				name, conferences.DCWNote))
		default:
			problems = append(problems, fmt.Sprintf(
				"AllowRobotsDisallowed names %q, which is not an overridable robots-restricted source (want one of %q, %q)",
				name, ercot.Source, tceq.NSRName))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("sources/all: invalid configuration: %s", strings.Join(problems, "; "))
	}
	return nil
}

// SanctionedAutomationNote restates ERCOT's compliance gap for CLI help text,
// so the CLI does not have to reach into the ercot package for a string.
const SanctionedAutomationNote = ercot.SanctionedAutomationNote

// EnvFERCAPIKey names the environment variable both binaries read
// [Config.FERCAPIKey] from.
//
// It lives here rather than being spelled out in each command so that the CLI
// and the Lambda worker cannot end up reading differently-named variables for
// the same secret — the same reason cmd/lambda-worker keeps its variable names
// as constants.
const EnvFERCAPIKey = "FERC_API_KEY"
