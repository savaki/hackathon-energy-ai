package conferences

// UnavailableSource records a conference source that was investigated and found
// unreachable, together with why.
//
// It exists so the finding survives. Every one of these looks promising from
// the outside, and without a written record the next person to plan a crawl
// spends an afternoon rediscovering the same 403.
type UnavailableSource struct {
	// Name is the human name of the source.
	Name string `json:"name"`
	// URL is what was attempted.
	URL string `json:"url"`
	// Reason is why it cannot be crawled.
	Reason string `json:"reason"`
	// Blocker classifies the obstacle: "robots" is a publisher's stated
	// exclusion and is binding here; "anti-bot" is a technical block that is
	// not a statement of licence but is equally impassable.
	Blocker string `json:"blocker"`
	// VerifiedOn is the date the finding was confirmed, ISO 8601. These are
	// perishable facts.
	VerifiedOn string `json:"verified_on"`
}

// VerificationDate is when every live claim in this package was confirmed.
const VerificationDate = "2026-08-06"

// KnownUnavailable lists the conference sources that exist, look useful, and
// cannot be crawled. [DCWCrawler] is deliberately not in this list: it has a
// real crawler that refuses, so that `crawlctl sources` reports the restriction
// rather than leaving it to a comment.
var KnownUnavailable = []UnavailableSource{
	{
		Name:       "CERAWeek",
		URL:        "https://ceraweek.com/",
		Reason:     "Akamai returns 403 to automated clients, including on /robots.txt itself, so the publisher's rules cannot even be read. Do not attempt.",
		Blocker:    "anti-bot",
		VerifiedOn: VerificationDate,
	},
	{
		Name:       "Reuters Events (Energy)",
		URL:        "https://events.reutersevents.com/",
		Reason:     "DataDome challenges every request, including /robots.txt. Do not attempt.",
		Blocker:    "anti-bot",
		VerifiedOn: VerificationDate,
	},
	{
		Name:   "Gastech separate speakers endpoint",
		URL:    "https://tcagenda2023.s.cmshelp.dk/agendaList/GetAllAgendaSpeakersApiDataAll",
		Reason: "tcagenda2023.s.cmshelp.dk serves \"User-agent: * / Disallow: /\". It is also unnecessary: linkedinLink, the field it was wanted for, is present in the agenda payload the Gastech crawler already fetches from an unrestricted host.",

		Blocker:    "robots",
		VerifiedOn: VerificationDate,
	},
}
