package sec

import (
	"strings"
)

// Source is the registry name of the EDGAR full-text-search crawler.
const Source = "sec.fts"

// SchemaVersion is the version of the emitted payload shapes.
const SchemaVersion = 1

// DatasetHits is the record dataset: one row per (query, filing document) the
// full-text search matched.
const DatasetHits = "fts_hits"

// Raw-artifact prefixes under raw/sec.fts/. A search capture and a fetched
// filing document are different shapes and are filed apart.
const (
	// RawSearch holds one merged full-text-search response for one query and
	// one date window.
	RawSearch = "fts"
	// RawDocument holds one filing document fetched verbatim from
	// /Archives/edgar/data/ for downstream NLP.
	RawDocument = "document"
)

// QuerySpec is one named, versioned full-text-search query.
//
// The name is part of every emitted record's natural key, so it must never be
// reused for a different phrase: rename the query instead, and bump Version
// when the phrase or form set is tuned so a consumer can tell which vintage of
// the query produced a row.
type QuerySpec struct {
	// Name is this package's stable key for the query. Lower-case slug; it
	// appears in job params, checkpoint state, artifact keys and natural keys.
	Name string
	// Phrase is the exact phrase searched. It is sent quoted, so EDGAR matches
	// it as a phrase rather than as loose terms.
	Phrase string
	// Forms restricts the search to these root form types, e.g. "8-K".
	// Empty means all forms, which no catalog query uses: unscoped queries are
	// where precision goes to die.
	Forms []string
	// Version is bumped when Phrase or Forms are tuned. Zero marks an ad-hoc
	// query built at runtime rather than shipped in the catalog.
	Version int
	// Rationale records why the query earns its place, with the live-verified
	// hit counts that justified the form scoping.
	Rationale string
}

// Form sets used by the default catalog.
var (
	// FormsCurrent is the 8-K family only: press-release and material-contract
	// exhibits, where a signed agreement is announced as an event.
	FormsCurrent = []string{"8-K"}
	// FormsPeriodic adds the annual and quarterly reports, where project
	// discussions live in MD&A and the exhibit index.
	FormsPeriodic = []string{"8-K", "10-K", "10-Q"}
)

// DefaultQueries returns the shipped query catalog, in a stable order.
//
// It is deliberately small and high-precision: every phrase is matched
// exactly, every query is form-scoped, and the volume claims in the rationales were
// measured live on 2026-08-08. Broad-recall harvesting is what the per-project
// ad-hoc path ([AdHocQuery]) is for, one entity at a time.
func DefaultQueries() []QuerySpec {
	return []QuerySpec{
		{
			Name:    "interconnection-agreement",
			Phrase:  "interconnection agreement",
			Forms:   FormsPeriodic,
			Version: 1,
			Rationale: "An executed interconnection agreement names a project, a transmission counterparty and " +
				"usually a capacity and an in-service date. 792 hits under 8-K alone since 2001 (verified 2026-08-08), " +
				"so the full 8-K/10-K/10-Q scope stays well inside the 10,000-result window when windowed by date.",
		},
		{
			Name:    "power-purchase-agreement",
			Phrase:  "power purchase agreement",
			Forms:   FormsCurrent,
			Version: 1,
			Rationale: "A signed PPA is the strongest single origination signal EDGAR carries. Scoped to 8-K only: " +
				"unscoped, the phrase returns >=10,000 hits (EDGAR reports relation \"gte\" at the cap, verified " +
				"2026-08-08), and the 10-K/10-Q surplus is mostly risk-factor boilerplate. The 8-K exhibits are the " +
				"announcements.",
		},
		{
			Name:    "combined-cycle",
			Phrase:  "combined-cycle",
			Forms:   FormsCurrent,
			Version: 1,
			Rationale: "Thermal-project vocabulary. 8-K only: the phrase saturates IPP annual reports, but an 8-K " +
				"that says combined-cycle is announcing a plant transaction, a COD or an outage.",
		},
		{
			Name:    "behind-the-meter",
			Phrase:  "behind-the-meter",
			Forms:   FormsPeriodic,
			Version: 1,
			Rationale: "Colocation and BTM supply deals - the load side of early-stage origination - are discussed " +
				"in MD&A before they are separately announced, so the periodic forms are in scope.",
		},
		{
			Name:    "data-center-campus",
			Phrase:  "data center campus",
			Forms:   FormsPeriodic,
			Version: 1,
			Rationale: "Load-driven origination in the issuer's own words. 129 hits across 8-K/10-K/10-Q in " +
				"calendar 2025 (verified 2026-08-08): low volume, and nearly every hit names a site.",
		},
	}
}

// QueryByName returns the catalog query registered under a name.
func QueryByName(name string) (QuerySpec, bool) {
	for _, q := range DefaultQueries() {
		if q.Name == name {
			return q, true
		}
	}
	return QuerySpec{}, false
}

// AdHocPrefix marks a query built at runtime from job params rather than
// shipped in the catalog. Ad-hoc queries never advance a checkpoint: their
// windows belong to the caller, not to the incremental crawl.
const AdHocPrefix = "adhoc-"

// AdHocQuery builds a per-project query from a phrase supplied in job params,
// which is how the entity-resolution layer asks "search EDGAR for this LLC
// name". Empty forms default to [FormsPeriodic]: a project vehicle worth
// resolving is worth finding in an exhibit index too.
func AdHocQuery(phrase string, forms []string) QuerySpec {
	if len(forms) == 0 {
		forms = FormsPeriodic
	}
	return QuerySpec{
		Name:   AdHocPrefix + slug(phrase),
		Phrase: strings.TrimSpace(phrase),
		Forms:  forms,
	}
}

// IsAdHoc reports whether a query name was built by [AdHocQuery].
func IsAdHoc(name string) bool { return strings.HasPrefix(name, AdHocPrefix) }

// slug reduces a phrase to a lower-case key segment: runs of anything outside
// [a-z0-9] collapse to one hyphen. Deterministic, so the same phrase always
// yields the same ad-hoc query name and therefore the same record identity.
func slug(s string) string {
	var b strings.Builder
	pending := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if pending && b.Len() > 0 {
				b.WriteByte('-')
			}
			pending = false
			b.WriteRune(r)
		default:
			pending = true
		}
	}
	if b.Len() == 0 {
		return "query"
	}
	return b.String()
}

// UnavailableSource records a transcript source that was investigated and found
// unusable, together with why. Same shape and same purpose as the conferences
// package's list: the finding must survive, or the next person to plan an
// earnings-call crawl spends an afternoon rediscovering the same wall.
type UnavailableSource struct {
	// Name is the human name of the source.
	Name string `json:"name"`
	// URL is what was attempted.
	URL string `json:"url"`
	// Reason is why it cannot be crawled.
	Reason string `json:"reason"`
	// Blocker classifies the obstacle: "anti-bot" is a technical wall,
	// "robots" a stated exclusion, "terms" a licence restriction that survives
	// even a successful fetch.
	Blocker string `json:"blocker"`
	// VerifiedOn is the date the finding was confirmed, ISO 8601.
	VerifiedOn string `json:"verified_on"`
}

// VerificationDate is when every live claim in this package was confirmed.
const VerificationDate = "2026-08-08"

// KnownUnavailable lists the earnings-call transcript sources that exist, look
// useful, and cannot be used. EDGAR full-text search is this package's
// deliberate substitute for all of them: the material substance of a
// transcript - what a public developer, utility or IPP says about named
// projects and timelines - lands in the issuer's own 8-K press-release
// exhibits (earnings releases, sometimes prepared remarks) and 10-K/10-Q
// project discussions, which are public records with no republication
// restriction.
var KnownUnavailable = []UnavailableSource{
	{
		Name: "Seeking Alpha earnings-call transcripts",
		URL:  "https://seekingalpha.com/earnings/earnings-call-transcripts",
		Reason: "robots.txt names roughly one hundred crawlers individually - ClaudeBot and Claude-User among " +
			"them - each with Disallow: /, and the transcript index answers 403 to a declared crawler " +
			"user-agent anyway. Transcripts are also login-gated and licence-restricted content. A site that " +
			"names AI crawlers has expressed an intent that changing our user-agent would route around. " +
			"Do not attempt.",
		Blocker:    "anti-bot",
		VerifiedOn: VerificationDate,
	},
	{
		Name: "Motley Fool earnings-call transcripts",
		URL:  "https://www.fool.com/earnings-call-transcripts/",
		Reason: "robots.txt does not exclude the transcript pages, but the transcripts are produced under " +
			"licence and fool.com's terms of use prohibit republication and redistribution - which is exactly " +
			"what storing them in this system's object store would be. Fetchable is not the same as usable.",
		Blocker:    "terms",
		VerifiedOn: VerificationDate,
	},
}
