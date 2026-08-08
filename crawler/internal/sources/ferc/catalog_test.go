package ferc_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/ferc"
)

// The two fixtures are the same live catalog captured on 2026-08-05, once as
// the served HTML page and once as the bare JSON payload the same registry is
// available as. Both must parse.
const (
	catalogHTML = "datacatalog.html"
	catalogJSON = "datacatalog-next-data.json"
)

func loadCatalog(t *testing.T, file string) *ferc.Catalog {
	t.Helper()
	c, err := ferc.ParseCatalog(readFixture(t, file), ferc.DefaultCatalogURL)
	if err != nil {
		t.Fatalf("ParseCatalog(%s) error = %v", file, err)
	}
	return c
}

func TestParseCatalog_acceptsBothTheHTMLPageAndTheBareJSON(t *testing.T) {
	t.Parallel()
	// The JSON form lives at /_next/data/{buildId}/datacatalog.json and the
	// buildId changes on every FERC deploy, so the HTML page is the stable
	// entry point — but both must work.
	for _, file := range []string{catalogHTML, catalogJSON} {
		c := loadCatalog(t, file)
		if len(c.Datasets) != 38 {
			t.Errorf("%s: got %d datasets, want the 38 captured live", file, len(c.Datasets))
		}
	}
}

func TestParseCatalog_rejectsUnusablePages(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"html with no next data", "<!DOCTYPE html><html><body>Down for maintenance</body></html>"},
		{"unterminated script", `<script id="__NEXT_DATA__" type="application/json">{"props":`},
		{"valid json, no datasets", `{"props":{"pageProps":{"datasets":[]}}}`},
		{"json that is not the catalog", `{"hello":"world"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ferc.ParseCatalog([]byte(tc.body), ferc.DefaultCatalogURL)
			if !errors.Is(err, ferc.ErrCatalogUnparseable) {
				t.Fatalf("error = %v, want one wrapping ErrCatalogUnparseable", err)
			}
		})
	}
}

// TestResolve_findsDatasetsByNameNotByHardcodedID is the requirement that FERC
// itself motivates: it warns that dataset identifiers may change, so resolving
// 14/16/26/35/36/37 as constants is a latent bug that would silently ingest the
// wrong table under the right name.
func TestResolve_findsDatasetsByNameNotByHardcodedID(t *testing.T) {
	t.Parallel()
	c := loadCatalog(t, catalogHTML)

	// The IDs below are the values observed live on 2026-08-05. They are
	// asserted only to prove that name resolution reaches the right table; no
	// production code path reads them.
	cases := []struct {
		spec      ferc.DatasetSpec
		wantID    int
		wantTitle string
	}{
		{ferc.SpecForm556Main, 35, "FERC Form 556"},
		{ferc.SpecForm556Direct, 36, "Direct Ownership"},
		{ferc.SpecForm556Upstream, 37, "Upstream (Indirect) Ownership"},
		{ferc.SpecMBREntitiesToEntities, 14, "Entities to Entities"},
		{ferc.SpecMBREntitiesToGenAssets, 16, "Entities to Gen Assets"},
		{ferc.SpecCIDListing, 26, "FERC Company Identifier Listing"},
	}
	for _, tc := range cases {
		t.Run(tc.spec.Key, func(t *testing.T) {
			t.Parallel()
			got, err := c.Resolve(tc.spec)
			if err != nil {
				t.Fatalf("Resolve(%s) error = %v", tc.spec.Key, err)
			}
			if got.DatasetID != tc.wantID {
				t.Errorf("DatasetID = %d, want %d", got.DatasetID, tc.wantID)
			}
			if got.DatasetTitle != tc.wantTitle {
				t.Errorf("DatasetTitle = %q, want %q", got.DatasetTitle, tc.wantTitle)
			}
			if got.URLPath == "" {
				t.Error("URLPath is empty")
			}
		})
	}
}

func TestResolve_survivesAnIDChange(t *testing.T) {
	t.Parallel()
	// Simulate FERC renumbering every dataset. Name resolution must be
	// unaffected; anything keyed on the old number would break.
	c := loadCatalog(t, catalogHTML)
	before, err := c.Resolve(ferc.SpecForm556Upstream)
	if err != nil {
		t.Fatal(err)
	}
	for i := range c.Datasets {
		c.Datasets[i].DatasetID += 1000
		c.Datasets[i].AssetID += 1000
	}
	after, err := c.Resolve(ferc.SpecForm556Upstream)
	if err != nil {
		t.Fatalf("resolution broke when the IDs changed: %v", err)
	}
	if after.DatasetTitle != before.DatasetTitle {
		t.Errorf("resolved a different dataset: %q vs %q", after.DatasetTitle, before.DatasetTitle)
	}
	if after.DatasetID != before.DatasetID+1000 {
		t.Errorf("DatasetID = %d, want the new value %d", after.DatasetID, before.DatasetID+1000)
	}
}

func TestResolve_aliasesCoverFERCsOwnNaming(t *testing.T) {
	t.Parallel()
	c := loadCatalog(t, catalogHTML)
	// docs/SOURCES.md calls dataset 26 the "CID Listing"; FERC catalogues it as
	// "FERC Company Identifier Listing" under "Company Registration". A spec
	// written from the documentation must still resolve.
	got, err := c.Resolve(ferc.SpecCIDListing)
	if err != nil {
		t.Fatalf("Resolve(cid_listing) error = %v", err)
	}
	if got.AssetTitle != "Company Registration" {
		t.Errorf("AssetTitle = %q", got.AssetTitle)
	}
	// Any of the known names may be the spec's primary title, with the rest as
	// aliases — which is what a spec written from the documentation looks like,
	// since docs/SOURCES.md leads with "CID Listing".
	titles := append([]string{ferc.SpecCIDListing.Dataset}, ferc.SpecCIDListing.Aliases...)
	for i, primary := range titles {
		spec := ferc.SpecCIDListing
		spec.Dataset = primary
		spec.Aliases = append(append([]string{}, titles[:i]...), titles[i+1:]...)
		resolved, err := c.Resolve(spec)
		if err != nil {
			t.Errorf("Resolve with primary title %q failed: %v", primary, err)
			continue
		}
		if resolved.DatasetID != got.DatasetID {
			t.Errorf("primary title %q resolved to dataset %d, want %d", primary, resolved.DatasetID, got.DatasetID)
		}
	}

	// An alias that names nothing in the catalog must still fail.
	spec := ferc.SpecCIDListing
	spec.Dataset, spec.Aliases = "Not A Real Table", []string{"Also Not Real"}
	if _, err := c.Resolve(spec); !errors.Is(err, ferc.ErrDatasetNotFound) {
		t.Errorf("aliases must not make an unknown dataset resolve: %v", err)
	}
}

func TestResolve_missingDatasetFailsLoudlyAndNamesTheAlternatives(t *testing.T) {
	t.Parallel()
	c := loadCatalog(t, catalogHTML)

	t.Run("renamed dataset", func(t *testing.T) {
		t.Parallel()
		spec := ferc.DatasetSpec{
			Key: "gone", Asset: "Market-Based Rate Database",
			Dataset: "Entities to Something FERC Deleted", Required: true,
		}
		_, err := c.Resolve(spec)
		if !errors.Is(err, ferc.ErrDatasetNotFound) {
			t.Fatalf("error = %v, want one wrapping ErrDatasetNotFound", err)
		}
		// The realistic failure is a rename, so the reader needs the new names.
		if !strings.Contains(err.Error(), "Entities to Gen Assets") {
			t.Errorf("error does not list the datasets that do exist: %v", err)
		}
	})

	t.Run("renamed asset", func(t *testing.T) {
		t.Parallel()
		spec := ferc.DatasetSpec{Key: "gone", Asset: "No Such Asset", Dataset: "x", Required: true}
		_, err := c.Resolve(spec)
		if !errors.Is(err, ferc.ErrDatasetNotFound) {
			t.Fatalf("error = %v", err)
		}
		if !strings.Contains(err.Error(), "Market-Based Rate Database") {
			t.Errorf("error does not list the assets that do exist: %v", err)
		}
	})
}

func TestResolveAll_reportsEveryMissingRequiredDataset(t *testing.T) {
	t.Parallel()
	c := loadCatalog(t, catalogHTML)
	specs := []ferc.DatasetSpec{
		ferc.SpecForm556Direct,
		{Key: "missing_a", Asset: "Market-Based Rate Database", Dataset: "Nope A", Required: true},
		{Key: "missing_b", Asset: "Market-Based Rate Database", Dataset: "Nope B", Required: true},
		{Key: "optional", Asset: "Market-Based Rate Database", Dataset: "Nope C", Required: false},
	}
	resolved, err := c.ResolveAll(specs)
	if err == nil {
		t.Fatal("expected an aggregate error")
	}
	// An operator fixing a FERC rename needs to see all of them at once.
	for _, want := range []string{"Nope A", "Nope B"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("aggregate error omits %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "Nope C") {
		t.Error("an optional dataset must not make ResolveAll fail")
	}
	if _, ok := resolved[ferc.SpecForm556Direct.Key]; !ok {
		t.Error("the datasets that did resolve must still be returned")
	}
}

func TestDownloadURL_requiresAnAPIKeyAndSaysHowToGetOne(t *testing.T) {
	t.Parallel()
	c := loadCatalog(t, catalogHTML)
	d, err := c.Resolve(ferc.SpecForm556Upstream)
	if err != nil {
		t.Fatal(err)
	}

	// As of 2026-08-05 every path under api.data.ferc.gov/v1/ answers an
	// unauthenticated request with 403 API_KEY_MISSING.
	if _, err := ferc.DownloadURL(ferc.DefaultAPIBase, "", d, ""); !errors.Is(err, ferc.ErrAPIKeyRequired) {
		t.Fatalf("error = %v, want one wrapping ErrAPIKeyRequired", err)
	} else if !strings.Contains(err.Error(), ferc.APIKeySignupURL) {
		t.Errorf("the error must tell its reader how to fix itself: %v", err)
	}

	u, err := ferc.DownloadURL(ferc.DefaultAPIBase, "", d, "SECRETKEY")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(u, "SECRETKEY") {
		t.Errorf("URL = %q, API key must not be embedded in durable URLs", u)
	}
	if !strings.Contains(u, "/dataset/37/") {
		t.Errorf("URL = %q, want the resolved dataset id substituted", u)
	}

	// The template is overridable because the exact route could not be
	// confirmed without a key.
	custom, err := ferc.DownloadURL(ferc.DefaultAPIBase, "/bulk/{slug}.csv?format=csv", d, "K")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(custom, "/bulk/ferc-form-556") || strings.Contains(custom, "api_key=") {
		t.Errorf("custom template URL = %q", custom)
	}
}

func TestSpecByKey_coversEveryCrawledDataset(t *testing.T) {
	t.Parallel()
	specs := ferc.DatasetSpecs()
	if len(specs) != 6 {
		t.Fatalf("DatasetSpecs() has %d entries, want 6", len(specs))
	}
	seen := map[string]bool{}
	for _, s := range specs {
		if seen[s.Key] {
			t.Errorf("duplicate spec key %q", s.Key)
		}
		seen[s.Key] = true
		got, ok := ferc.SpecByKey(s.Key)
		if !ok || got.Key != s.Key {
			t.Errorf("SpecByKey(%q) failed", s.Key)
		}
		if s.Regime != ferc.RegimeForm556 && s.Regime != ferc.RegimeMBR {
			t.Errorf("spec %q has no regime", s.Key)
		}
	}
	if _, ok := ferc.SpecByKey("nope"); ok {
		t.Error("SpecByKey returned a spec for an unknown key")
	}
}
