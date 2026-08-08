package oempress

import "time"

// Source is the registry source prefix and the [core.Envelope] Source value for
// every record this package emits. Both publishers write under it, so a
// consumer joins GE Vernova and Siemens Energy rows without knowing which
// adapter produced them.
const Source = "oempress"

// Name is the registry key for the crawler. One crawler serves every
// configured publisher; the publisher is a job parameter, not a registry
// entry, so adding an OEM is a configuration change.
const Name = "oempress"

// SchemaVersion is the payload schema version stamped on every envelope this
// package emits unless the config overrides it.
const SchemaVersion = 1

// DatasetPressRelease is the one dataset this package emits: one row per press
// release per publisher.
const DatasetPressRelease = "press_release"

// Raw-artifact prefixes under raw/oempress/. They name the shape of the
// captured bytes, not the record dataset they feed.
const (
	// RawIndex holds a discovery document: an RSS feed (GE Vernova) or a
	// sitemap urlset (Siemens Energy).
	RawIndex = "index"
	// RawArticle holds one press-release HTML page, verbatim.
	RawArticle = "article"
)

// Metadata keys written alongside a raw artifact. A parse job reconstructs
// provenance from these rather than re-deriving it, so a parser fix is
// replayable against bytes already captured.
const (
	// MetaSourceURL records the URL the artifact was fetched from.
	MetaSourceURL = "source_url"
	// MetaFetchedAt records the fetch time as RFC 3339.
	MetaFetchedAt = "fetched_at"
	// MetaDataset records which raw prefix the artifact belongs to.
	MetaDataset = "dataset"
	// MetaPublisher records the publisher slug the artifact was fetched for.
	MetaPublisher = "publisher"
	// MetaDoc records which document kind the artifact is, [DocIndex] or
	// [DocArticle].
	MetaDoc = "doc"
	// MetaPublishedAt records the publish date the discovery document carried
	// for an article URL (the RSS <pubDate>), as RFC 3339. It is the fallback
	// ObservedAt for a page that publishes no date of its own.
	MetaPublishedAt = "published_at"
)

// Job parameter keys. They are the only contract between a discover job and
// the fetch and parse jobs it fans out into.
const (
	// ParamPublisher carries the publisher slug.
	ParamPublisher = "publisher"
	// ParamURL carries an absolute URL to fetch.
	ParamURL = "url"
	// ParamDoc carries a [DocKind].
	ParamDoc = "doc"
	// ParamPublishedAt carries an RSS publish date forward, RFC 3339.
	ParamPublishedAt = "published_at"
	// ParamArtifactKey names the stored artifact a parse job reads.
	ParamArtifactKey = "artifact_key"
	// ParamSourceURL and ParamFetchedAt let a replay override stored metadata.
	ParamSourceURL = "source_url"
	ParamFetchedAt = "fetched_at"
)

// DocKind classifies an artifact so a parse job knows what it is holding
// without sniffing the bytes.
type DocKind string

const (
	// DocIndex is a discovery document (RSS feed or sitemap urlset).
	DocIndex DocKind = "index"
	// DocArticle is a press-release HTML page.
	DocArticle DocKind = "article"
)

// IndexEntry is one article named by a discovery document.
type IndexEntry struct {
	// URL is the absolute article URL as the publisher listed it.
	URL string
	// Title is the listed headline, where the document carries one (RSS does,
	// a sitemap does not).
	Title string
	// PublishedAt is the listed publish time, or zero when the document
	// carries none. It rides along to the parse stage as a fallback
	// ObservedAt; the article's own JSON-LD date wins when present.
	PublishedAt time.Time
}

// Article is what a publisher adapter extracts from one press-release page.
// It is an intermediate, not the payload: the crawler wraps it into a
// [PressRelease] with the derived order signals attached.
type Article struct {
	// Title is the published headline.
	Title string
	// Dek is the published summary or lead paragraph, plain text, where the
	// page carries one. Empty when the publisher prints none.
	Dek string
	// Body is the press-release text with HTML stripped: title-to-signature
	// prose only, no navigation, no "About the company" boilerplate.
	Body string
	// Location is the dateline location where the page publishes one
	// structurally (Siemens Energy's locationCreated). Empty otherwise.
	Location string
	// PublishedAt and UpdatedAt are the page's own timestamps (JSON-LD
	// datePublished / dateModified), zero when absent.
	PublishedAt time.Time
	UpdatedAt   time.Time
}

// PressRelease is the payload of the oempress/press_release dataset: one press
// release as one publisher published it.
//
// Natural key: (Publisher, URL) — the canonicalised article URL. A publisher's
// CMS ids are not exposed on either site, and the URL is the one identifier
// both publishers keep stable and public.
type PressRelease struct {
	// Publisher is the adapter slug, e.g. "gevernova" or "siemensenergy".
	Publisher string `json:"publisher"`
	// URL is the canonical article URL (fragment and query stripped, host
	// lower-cased). It is the second half of the natural key.
	URL string `json:"url"`

	// Title is the published headline.
	Title string `json:"title"`
	// PublishedAt is the publisher's own publish time. It is what ObservedAt
	// is set from, and is zero only when the page and the discovery document
	// both failed to date it — which is surfaced, not smoothed over.
	PublishedAt time.Time `json:"published_at"`
	// UpdatedAt is the publisher's last-modified time, zero when unpublished.
	UpdatedAt time.Time `json:"updated_at"`
	// Location is the structural dateline location, where published.
	Location string `json:"location,omitempty"`

	// Dek is the published summary, plain text. Empty when the publisher
	// prints none (GE Vernova pages carry no summary; the RSS teaser is a
	// mid-sentence truncation and is deliberately not substituted).
	Dek string `json:"dek,omitempty"`
	// Body is the press-release prose with HTML stripped.
	Body string `json:"body"`

	// OrderSignals is DERIVED — a keyword match over Title, Dek and Body.
	// See [DeriveOrderSignals].
	OrderSignals OrderSignals `json:"order_signals"`
}
