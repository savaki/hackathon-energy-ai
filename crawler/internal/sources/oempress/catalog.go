package oempress

// UnavailableSource records an OEM/EPC press source that was investigated and
// found unusable, together with why.
//
// It exists so the finding survives. Every one of these looks promising from
// the outside, and without a written record the next person to plan a crawl
// spends an afternoon rediscovering the same dead end.
type UnavailableSource struct {
	// Name is the human name of the source.
	Name string `json:"name"`
	// URL is what was attempted.
	URL string `json:"url"`
	// Reason is why it cannot be used.
	Reason string `json:"reason"`
	// Blocker classifies the obstacle: "robots" is a publisher's stated
	// exclusion and is binding here; "anti-bot" is a technical block that is
	// not a statement of licence but is equally impassable; "wrong-content"
	// means the endpoint answers but does not serve what its URL promises.
	Blocker string `json:"blocker"`
	// VerifiedOn is the date the finding was confirmed, ISO 8601. These are
	// perishable facts.
	VerifiedOn string `json:"verified_on"`
}

// DeferredSource records a publisher that was probed, found crawlable, and
// deliberately not implemented yet — with the discovery mechanics already
// established so implementing it later starts from facts, not from scratch.
type DeferredSource struct {
	// Name is the human name of the publisher.
	Name string `json:"name"`
	// URL is the newsroom or discovery document probed.
	URL string `json:"url"`
	// Finding is what the probe established: robots posture and the discovery
	// mechanism an adapter would use.
	Finding string `json:"finding"`
	// VerifiedOn is the date the probe ran, ISO 8601.
	VerifiedOn string `json:"verified_on"`
}

// VerificationDate is when every live claim in this package was confirmed.
const VerificationDate = "2026-08-08"

// KnownUnavailable lists the discovery endpoints that exist, look useful, and
// must not be wired up. Neither shipped publisher is robots-blocked anywhere
// it matters — the entry here is a trap of a different kind, recorded so
// nobody falls into it twice.
var KnownUnavailable = []UnavailableSource{
	{
		Name: "GE Vernova site-wide RSS",
		URL:  "https://www.gevernova.com/rss.xml",
		Reason: "Answers HTTP 200 with application/rss+xml and looks exactly like the press feed a crawler wants, " +
			"but it is the corporate-site Drupal feed: 10 items, investor-events and leadership pages " +
			"(/investors/events/..., /company/leadership/...), zero press releases. The real press feed is " +
			"https://www.gevernova.com/news/subscribe/all/rss.xml, which the GE Vernova adapter uses.",
		Blocker:    "wrong-content",
		VerifiedOn: VerificationDate,
	},
}

// KnownDeferred lists OEM/EPC publishers probed on [VerificationDate], found
// crawlable, and not yet implemented. All three permit crawling under
// "User-agent: *"; none needs anti-bot workarounds. They are adapters waiting
// to be written, not obstacles.
var KnownDeferred = []DeferredSource{
	{
		Name: "Mitsubishi Power",
		URL:  "https://power.mhi.com/",
		Finding: "robots.txt disallows only internal search pages (/search-page.html and variants); " +
			"/news answers 200 and a sitemap is declared at https://power.mhi.com/sitemap.xml. " +
			"No RSS found (/rss/news.rss is 404), so an adapter would be sitemap-driven like Siemens Energy.",
		VerifiedOn: VerificationDate,
	},
	{
		Name: "Bechtel",
		URL:  "https://www.bechtel.com/media",
		Finding: "robots.txt (WordPress/Yoast) disallows only /wp-json/ and sets Crawl-delay: 10, which the " +
			"fetch layer's per-host rate limit must honour. /newsroom/ 302s to /media. Sitemap index at " +
			"https://www.bechtel.com/sitemap_index.xml.",
		VerifiedOn: VerificationDate,
	},
	{
		Name: "Kiewit",
		URL:  "https://www.kiewit.com/",
		Finding: "robots.txt disallows only /wp-content/uploads/wpforms/ and sets Crawl-delay: 10. " +
			"/news/ is 404 — do not guess newsroom paths; the article inventory is " +
			"https://www.kiewit.com/article-sitemap.xml, declared in the sitemap index.",
		VerifiedOn: VerificationDate,
	},
}
