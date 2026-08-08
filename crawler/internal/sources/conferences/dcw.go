package conferences

import (
	"context"
	"errors"
	"fmt"

	"github.com/matt/energy-crawler/internal/core"
)

// DCWName is the registry key for the Data Center World schedule crawler.
const DCWName = "conferences.dcw"

// DCWScheduleHost is the host this crawler would read if it were permitted to.
// It is named here so `crawlctl sources` and a compliance review can see
// exactly what is being declined.
const DCWScheduleHost = "schedule.dcwpower.com"

// DCWRobotsRule is the verbatim, load-bearing part of
// https://schedule.dcwpower.com/robots.txt as read on 2026-08-06.
//
// It is quoted in full rather than summarised because the summary is the part
// people argue with. Eight AI-crawler tokens are named individually, one of
// them ours.
const DCWRobotsRule = `User-agent: *
Content-Signal: search=yes,ai-train=no,use=reference
Allow: /

User-agent: Amazonbot
Disallow: /
User-agent: Applebot-Extended
Disallow: /
User-agent: Bytespider
Disallow: /
User-agent: CCBot
Disallow: /
User-agent: ClaudeBot
Disallow: /
User-agent: CloudflareBrowserRenderingCrawler
Disallow: /
User-agent: Google-Extended
Disallow: /
User-agent: GPTBot
Disallow: /
User-agent: meta-externalagent
Disallow: /`

// ErrDCWRobotsRestricted is returned by every [DCWCrawler] job.
//
// It is a policy refusal, not a transport failure: retrying will never help and
// the job should not be redelivered. There is deliberately no override — see
// [DCWCrawler].
var ErrDCWRobotsRestricted = errors.New(
	"conferences: schedule.dcwpower.com disallows this crawler by name in robots.txt")

// DCWNote is the compliance note the registry prints for this source.
const DCWNote = "schedule.dcwpower.com names ClaudeBot, GPTBot, CCBot, Amazonbot, Bytespider, " +
	"Google-Extended, Applebot-Extended and meta-externalagent individually with \"Disallow: /\", and sets " +
	"\"Content-Signal: search=yes,ai-train=no,use=reference\". Excluded from default runs, and unlike " +
	"tceq.nsr there is NO override: a site that names AI crawlers individually has expressed an intent " +
	"that a different user-agent would route around. Every job kind refuses before a request is built."

// DCWConfig configures [DCWCrawler].
//
// It has no AllowRobotsDisallowed field, and that absence is the design. Every
// other restricted source in this repo carries an operator override because the
// exclusion is a blanket "User-agent: *" that a bulk-data agreement could
// lift. This one names our crawler class specifically, so there is no version
// of "we decided to override it" that is not simply ignoring what the publisher
// said. Adding the field is the change to argue about in review; there is
// nothing to set today.
type DCWConfig struct {
	// ScheduleURL records what would be fetched. It is used only in the
	// refusal message.
	ScheduleURL string
}

// DefaultDCWScheduleURL is the schedule this crawler declines to fetch.
const DefaultDCWScheduleURL = "https://schedule.dcwpower.com/"

// withDefaults returns a copy of cfg with every unset field filled in.
func (c DCWConfig) withDefaults() DCWConfig {
	if c.ScheduleURL == "" {
		c.ScheduleURL = DefaultDCWScheduleURL
	}
	return c
}

// DCWCrawler is registered, reports itself robots-restricted, and refuses every
// job. It implements [core.Crawler].
//
// It exists rather than being left out because a source that is absent from the
// registry is indistinguishable from a source nobody thought of. Registering it
// makes the refusal appear in `crawlctl sources` next to the reason, so the
// decision is visible to the next person rather than buried in a design note.
//
// The temptation being declined is specific: schedule.dcwpower.com offers a
// public full-schedule CSV export, no login, one request for the entire
// programme. It is exactly the artifact this package wants and it is exactly
// what the robots.txt says not to take.
type DCWCrawler struct {
	cfg DCWConfig
}

// NewDCW returns the Data Center World crawler.
func NewDCW(cfg DCWConfig) *DCWCrawler {
	return &DCWCrawler{cfg: cfg.withDefaults()}
}

// compile-time assertion that the contract is satisfied.
var _ core.Crawler = (*DCWCrawler)(nil)

// Name returns the registry key, [DCWName].
func (c *DCWCrawler) Name() string { return DCWName }

// Config returns the effective configuration, defaults applied.
func (c *DCWCrawler) Config() DCWConfig { return c.cfg }

// RobotsRestricted reports true, unconditionally. It describes the publisher's
// robots.txt, which no configuration of ours changes.
func (c *DCWCrawler) RobotsRestricted() bool { return true }

// Seeds returns one discover job.
//
// It returns a job rather than nothing so the source behaves like every other
// one in the registry: `crawlctl seed --source=conferences.dcw
// --include-restricted` produces work, that work fails loudly with
// [ErrDCWRobotsRestricted], and the refusal is recorded in the run. A source
// that seeds nothing would instead look like a source with no work to do.
func (c *DCWCrawler) Seeds() []core.Job {
	return []core.Job{{
		Source:   DCWName,
		Kind:     core.KindDiscover,
		Priority: 0,
	}}
}

// Handle refuses every job kind, before any request is constructed.
//
// Discover refuses too, not just fetch. There is no compliant artifact for a
// parse job to read and no compliant URL for a discover job to enumerate, so
// refusing only at the fetch leg would let a run report a successful discovery
// of work that can never be done.
func (c *DCWCrawler) Handle(_ context.Context, job core.Job, _ core.Deps) (core.Result, error) {
	return core.Result{}, fmt.Errorf(
		"%w: refusing %s job for %s without contacting the host; robots.txt reads:\n%s",
		ErrDCWRobotsRestricted, job.Kind, c.cfg.ScheduleURL, DCWRobotsRule)
}
