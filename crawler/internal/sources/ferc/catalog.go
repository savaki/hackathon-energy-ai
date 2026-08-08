package ferc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Source is the registry name of the FERC crawler.
const Source = "ferc"

// SchemaVersion is the version of the emitted payload shapes.
const SchemaVersion = 1

// DefaultCatalogURL is the live data catalog. Its HTML carries a __NEXT_DATA__
// script whose props.pageProps.datasets array is the authoritative mapping from
// dataset name to numeric identifier.
//
// Verified 2026-08-05: docs/SOURCES.md gives this path as /data-assets/, which
// now returns 404. The live path is /datacatalog/.
const DefaultCatalogURL = "https://data.ferc.gov/datacatalog/"

// DefaultAPIBase is the bulk-data API root. Every path under /v1/ requires an
// api_key parameter as of 2026-08-05.
const DefaultAPIBase = "https://api.data.ferc.gov/v1"

// APIKeySignupURL is where an operator obtains a key. It is quoted in
// [ErrAPIKeyRequired] so the error tells its reader how to fix itself.
const APIKeySignupURL = "https://data.ferc.gov/developer/gettingstarted/sign-up-form/"

var (
	// ErrDatasetNotFound is returned when a dataset named in a [DatasetSpec] is
	// absent from the live catalog. It is deliberately fatal rather than a
	// fallback to a remembered numeric ID: FERC warns that identifiers may
	// change, so crawling whatever now sits at the old ID would silently ingest
	// the wrong table under the right name.
	ErrDatasetNotFound = errors.New("ferc: dataset not found in the live catalog")

	// ErrCatalogUnparseable is returned when the catalog page carries no
	// decodable __NEXT_DATA__ payload.
	ErrCatalogUnparseable = errors.New("ferc: could not parse the data catalog")

	// ErrAPIKeyRequired is returned when a bulk-data fetch is attempted with no
	// API key configured.
	ErrAPIKeyRequired = errors.New("ferc: the bulk data API requires an api_key")
)

// Dataset is one entry in FERC's data catalog.
type Dataset struct {
	// AssetTitle is the containing data asset, e.g. "Market-Based Rate Database".
	AssetTitle string `json:"asset_title"`
	// DatasetTitle is the table, e.g. "Entities to Gen Assets".
	DatasetTitle string `json:"dataset_title"`
	// Description is FERC's own summary.
	Description string `json:"description"`
	// AssetID and DatasetID are the numeric identifiers. They are resolved at
	// runtime and must never be hardcoded.
	AssetID   int `json:"pfdp_asset_id"`
	DatasetID int `json:"pfdp_dataset_id"`
	// URLPath is the catalog slug, "market-based-rate-database/entities-to-gen-assets".
	URLPath string `json:"pfdp_url"`
	// SecurityLevel is "Public" or otherwise.
	SecurityLevel string `json:"data_set_security_level"`
	// Industry and ProgramOffice are FERC's own classification.
	Industry      string `json:"industry"`
	ProgramOffice string `json:"program_office"`
}

// String renders the dataset for logs and errors.
func (d Dataset) String() string {
	return fmt.Sprintf("%s / %s (asset %d, dataset %d)", d.AssetTitle, d.DatasetTitle, d.AssetID, d.DatasetID)
}

// Catalog is the resolved set of FERC datasets.
type Catalog struct {
	// Datasets are every catalogued table.
	Datasets []Dataset
	// FetchedFrom is the URL the catalog came from.
	FetchedFrom string
}

// nextData is the subset of the Next.js payload this package reads.
type nextData struct {
	Props struct {
		PageProps struct {
			Datasets []Dataset `json:"datasets"`
		} `json:"pageProps"`
	} `json:"props"`
}

// ParseCatalog extracts the dataset registry from a catalog page.
//
// It accepts either the full HTML page or the bare JSON payload, because the
// same registry is served both as an embedded __NEXT_DATA__ script and at
// /_next/data/{buildId}/datacatalog.json — and the buildId in that path changes
// on every FERC deploy, so the HTML is the stable entry point.
func ParseCatalog(body []byte, sourceURL string) (*Catalog, error) {
	payload, err := extractNextData(body)
	if err != nil {
		return nil, err
	}
	var nd nextData
	if err := json.Unmarshal(payload, &nd); err != nil {
		return nil, fmt.Errorf("%w: decoding __NEXT_DATA__: %w", ErrCatalogUnparseable, err)
	}
	if len(nd.Props.PageProps.Datasets) == 0 {
		return nil, fmt.Errorf("%w: the catalog payload lists no datasets", ErrCatalogUnparseable)
	}
	return &Catalog{Datasets: nd.Props.PageProps.Datasets, FetchedFrom: sourceURL}, nil
}

// extractNextData returns the JSON payload from a catalog page, tolerating both
// the HTML wrapper and a bare JSON document.
func extractNextData(body []byte) ([]byte, error) {
	trimmed := bytes.TrimLeft(body, " \t\r\n\xef\xbb\xbf")
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: empty body", ErrCatalogUnparseable)
	}
	if trimmed[0] == '{' {
		return trimmed, nil
	}
	const marker = `id="__NEXT_DATA__"`
	idx := bytes.Index(body, []byte(marker))
	if idx < 0 {
		return nil, fmt.Errorf("%w: no __NEXT_DATA__ script in a %d byte page", ErrCatalogUnparseable, len(body))
	}
	open := bytes.IndexByte(body[idx:], '>')
	if open < 0 {
		return nil, fmt.Errorf("%w: unterminated __NEXT_DATA__ script tag", ErrCatalogUnparseable)
	}
	start := idx + open + 1
	end := bytes.Index(body[start:], []byte("</script>"))
	if end < 0 {
		return nil, fmt.Errorf("%w: unterminated __NEXT_DATA__ script body", ErrCatalogUnparseable)
	}
	return bytes.TrimSpace(body[start : start+end]), nil
}

// DatasetSpec names a dataset by what it is rather than by its numeric ID.
//
// Matching is on the asset and dataset titles, whitespace- and case-normalised,
// with Aliases covering FERC's own inconsistency: the CID listing is catalogued
// as "FERC Company Identifier Listing" but is universally called the CID
// Listing, including in docs/SOURCES.md.
type DatasetSpec struct {
	// Key is this package's stable name for the dataset. It is what appears in
	// job params and object keys, so it must never change even if FERC renames
	// the table.
	Key string
	// Asset is the expected asset title.
	Asset string
	// Dataset is the expected dataset title.
	Dataset string
	// Aliases are additional acceptable dataset titles.
	Aliases []string
	// Regime records which ownership regime this dataset belongs to.
	Regime Regime
	// Required marks a dataset whose absence should fail a crawl rather than
	// degrade it.
	Required bool
}

// The datasets this package crawls. Numeric IDs observed on 2026-08-05 are
// recorded in the comments as a cross-check only; nothing reads them.
var (
	// SpecForm556Main is the 132-column Form 556 main table (observed ID 35).
	SpecForm556Main = DatasetSpec{
		Key: "form556_main", Asset: "FERC Form 556: Certification of Qualifying Facility Status",
		Dataset: "FERC Form 556", Regime: RegimeForm556, Required: true,
	}
	// SpecForm556Direct is Form 556 direct ownership, WITH percentages
	// (observed ID 36, ~48,325 rows).
	SpecForm556Direct = DatasetSpec{
		Key: "form556_direct_ownership", Asset: "FERC Form 556: Certification of Qualifying Facility Status",
		Dataset: "Direct Ownership", Regime: RegimeForm556, Required: true,
	}
	// SpecForm556Upstream is Form 556 upstream ownership, the multi-hop chain
	// ordered by Sequence (observed ID 37, ~221,341 rows).
	SpecForm556Upstream = DatasetSpec{
		Key: "form556_upstream_ownership", Asset: "FERC Form 556: Certification of Qualifying Facility Status",
		Dataset: "Upstream (Indirect) Ownership",
		Aliases: []string{"Upstream Ownership", "Upstream Indirect Ownership"},
		Regime:  RegimeForm556, Required: true,
	}
	// SpecMBREntitiesToEntities is the MBR corporate edge list (observed ID 14).
	SpecMBREntitiesToEntities = DatasetSpec{
		Key: "mbr_entities_to_entities", Asset: "Market-Based Rate Database",
		Dataset: "Entities to Entities", Regime: RegimeMBR, Required: true,
	}
	// SpecMBREntitiesToGenAssets links entities to physical generation and
	// carries EIA_Plant_Code, the cross-domain join key (observed ID 16).
	SpecMBREntitiesToGenAssets = DatasetSpec{
		Key: "mbr_entities_to_gen_assets", Asset: "Market-Based Rate Database",
		Dataset: "Entities to Gen Assets",
		Aliases: []string{"Entities to Generation Assets"},
		Regime:  RegimeMBR, Required: true,
	}
	// SpecCIDListing is the company identifier registry (observed ID 26). FERC
	// catalogues it under "Company Registration", not "CID Listing".
	SpecCIDListing = DatasetSpec{
		Key: "cid_listing", Asset: "Company Registration",
		Dataset: "FERC Company Identifier Listing",
		Aliases: []string{"CID Listing", "Company Identifier Listing"},
		Regime:  RegimeMBR, Required: true,
	}
)

// DatasetSpecs returns every dataset this package crawls, in a stable order.
func DatasetSpecs() []DatasetSpec {
	return []DatasetSpec{
		SpecForm556Main,
		SpecForm556Direct,
		SpecForm556Upstream,
		SpecMBREntitiesToEntities,
		SpecMBREntitiesToGenAssets,
		SpecCIDListing,
	}
}

// SpecByKey returns the spec registered under a key.
func SpecByKey(key string) (DatasetSpec, bool) {
	for _, s := range DatasetSpecs() {
		if s.Key == key {
			return s, true
		}
	}
	return DatasetSpec{}, false
}

// Resolve finds the dataset a spec names.
//
// The error on failure lists the datasets that DO exist under the expected
// asset, because the realistic failure is FERC renaming a table rather than
// deleting the whole asset, and a reader needs the new name to fix the spec.
func (c *Catalog) Resolve(spec DatasetSpec) (Dataset, error) {
	wantAsset := field.Key(spec.Asset)
	titles := make([]string, 0, 1+len(spec.Aliases))
	titles = append(titles, field.Key(spec.Dataset))
	for _, a := range spec.Aliases {
		titles = append(titles, field.Key(a))
	}

	var assetMatches []Dataset
	for _, d := range c.Datasets {
		if field.Key(d.AssetTitle) != wantAsset {
			continue
		}
		assetMatches = append(assetMatches, d)
		got := field.Key(d.DatasetTitle)
		for _, want := range titles {
			if got == want {
				return d, nil
			}
		}
	}

	if len(assetMatches) == 0 {
		return Dataset{}, fmt.Errorf("%w: dataset %q: no asset titled %q; the catalog has %s",
			ErrDatasetNotFound, spec.Dataset, spec.Asset, quoteJoin(c.AssetTitles()))
	}
	available := make([]string, 0, len(assetMatches))
	for _, d := range assetMatches {
		available = append(available, d.DatasetTitle)
	}
	sort.Strings(available)
	return Dataset{}, fmt.Errorf("%w: %q has no dataset titled %q (aliases %s); it has %s",
		ErrDatasetNotFound, spec.Asset, spec.Dataset, quoteJoin(spec.Aliases), quoteJoin(available))
}

// ResolveAll resolves every spec, returning the map and an aggregate error
// naming every dataset that could not be found.
//
// Resolution failures are collected rather than returned on the first miss: an
// operator fixing a FERC rename needs to see all of them, not one per run.
func (c *Catalog) ResolveAll(specs []DatasetSpec) (map[string]Dataset, error) {
	out := make(map[string]Dataset, len(specs))
	var errs []error
	for _, s := range specs {
		d, err := c.Resolve(s)
		if err != nil {
			if s.Required {
				errs = append(errs, err)
			}
			continue
		}
		out[s.Key] = d
	}
	return out, errors.Join(errs...)
}

// AssetTitles returns the distinct asset titles in the catalog, sorted.
func (c *Catalog) AssetTitles() []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range c.Datasets {
		if !seen[d.AssetTitle] {
			seen[d.AssetTitle] = true
			out = append(out, d.AssetTitle)
		}
	}
	sort.Strings(out)
	return out
}

// DownloadURL returns the bulk-data URL for a dataset under an API base.
//
// The path template is configurable because the API is key-gated and its exact
// route could not be confirmed without one; see [Config.DownloadPathTemplate].
// The key is validated here but sent in the X-Api-Key request header by the
// crawler, keeping it out of durable queue payloads and logs.
func DownloadURL(base, template string, d Dataset, apiKey string) (string, error) {
	if apiKey == "" {
		return "", fmt.Errorf("%w: dataset %s; obtain a free key at %s",
			ErrAPIKeyRequired, d, APIKeySignupURL)
	}
	if template == "" {
		template = DefaultDownloadPathTemplate
	}
	path := strings.NewReplacer(
		"{dataset_id}", fmt.Sprint(d.DatasetID),
		"{asset_id}", fmt.Sprint(d.AssetID),
		"{slug}", d.URLPath,
	).Replace(template)
	return strings.TrimSuffix(base, "/") + path, nil
}

// DefaultDownloadPathTemplate is the bulk-download path under [DefaultAPIBase].
//
// It is a template, and overridable, for an honest reason: as of 2026-08-05
// every path under /v1/ answers an unauthenticated request with
// 403 API_KEY_INVALID, so the exact route could not be confirmed without a key.
// An operator with a key sets [Config.DownloadPathTemplate] once rather than
// waiting for a code change.
const DefaultDownloadPathTemplate = "/dataset/{dataset_id}/data/"

func quoteJoin(ss []string) string {
	if len(ss) == 0 {
		return "none"
	}
	q := make([]string, 0, len(ss))
	for _, s := range ss {
		q = append(q, `"`+s+`"`)
	}
	return strings.Join(q, ", ")
}
