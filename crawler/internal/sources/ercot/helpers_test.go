package ercot

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
	"github.com/matt/energy-crawler/internal/logging"
	storelocal "github.com/matt/energy-crawler/internal/store/local"
)

// Fixture files. All three are genuine ERCOT workbooks, trimmed to a few dozen
// rows per sheet with every header row, note row and merge left intact. Keeping
// real bytes matters more than keeping them small: a synthetic workbook would
// not have the stacked header, the footnote rows in the INR column or the
// 1-1-1900 sentinels that this parser exists to survive.
const (
	// fixtureJun2026 and fixtureJul2026 are consecutive modern editions, so the
	// diff between them is a real month-over-month diff.
	fixtureJun2026 = "testdata/gis_edition_2026_06.xlsx"
	fixtureJul2026 = "testdata/gis_edition_2026_07.xlsx"
	// fixtureLegacy is the December 2018 edition: a single "Project Details"
	// sheet, "GINR Study Phase", no small-gen sheet, and real 1-1-1900
	// sentinels.
	fixtureLegacy = "testdata/gis_edition_2018_12_legacy.xlsx"
	// fixtureDocList is a trimmed capture of the live archive listing.
	fixtureDocList = "testdata/doclist.json"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

// testDeps builds a core.Deps backed by a real local object store in a temp
// directory. Using the real store rather than a stub proves the object keys
// this package generates are ones the store will actually accept — it rejects
// path traversal, reserved suffixes and empty path elements.
func testDeps(t *testing.T, handler http.Handler) (core.Deps, *httptest.Server) {
	t.Helper()

	root := t.TempDir()
	store, err := storelocal.New(filepath.Join(root, "data"))
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	var srv *httptest.Server
	deps := core.Deps{
		Store: store,
		Clock: clock.NewFake(time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)),
		Log:   logging.Discard(),
	}
	if handler != nil {
		srv = httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		deps.HTTP = fetch.New(fetch.Config{
			UserAgent: "EnergyDataCrawlerTest/1.0 (+https://example.invalid; test@example.invalid)",
			Clock:     deps.Clock,
			// robots.txt is served by the same test server; see robotsAllowAll.
			DefaultRate: fetch.HostRate{RequestsPerSecond: 1000, Burst: 1000},
		})
	}
	return deps, srv
}

// robotsAllowAll wraps a handler with a permissive robots.txt so tests exercise
// the crawler rather than the robots policy. The robots policy itself is tested
// separately in TestDiscover_RobotsDisallowedIsRefusedByDefault.
func robotsAllowAll(h http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\n"))
	})
	mux.HandleFunc("/", h)
	return mux
}

// putArtifact stores a fixture workbook as though a fetch job had captured it,
// returning the object key. It is how parse and diff tests get their input
// without a network round trip.
func putArtifact(t *testing.T, deps core.Deps, fixture string, e Edition) string {
	t.Helper()
	body := readFixture(t, fixture)
	sum := contentSum(body)
	key := ArtifactKey(e, sum)
	meta := map[string]string{
		MetaSourceURL:       "https://www.ercot.com/misdownload/servlets/mirDownload?doclookupId=" + e.DocID,
		MetaFetchedAt:       time.Date(2026, 8, 6, 9, 0, 0, 0, time.UTC).Format(timeLayout),
		MetaDocID:           e.DocID,
		MetaPublishDate:     e.PublishDate.Format(timeLayout),
		MetaPeriod:          e.Period.String(),
		MetaFriendlyName:    e.FriendlyName,
		MetaConstructedName: e.ConstructedName,
		MetaReportTypeID:    ReportTypeID,
	}
	if err := deps.Store.Put(context.Background(), key, bytesReader(body), meta); err != nil {
		t.Fatalf("put artifact: %v", err)
	}
	return key
}

// edition builds an Edition for a period with a plausible ConstructedName, so
// that key parsing and predecessor discovery exercise the real name shape.
func edition(t *testing.T, docID string, year int, month time.Month, day int) Edition {
	t.Helper()
	// ERCOT publishes with a -05:00 offset; keeping it exercises the code paths
	// that must not normalise it away.
	loc := time.FixedZone("CDT", -5*60*60)
	pub := time.Date(year, month, day, 15, 39, 49, 0, loc)
	friendly := "GIS_Report_" + month.String() + "_" + itoa(year)
	return Edition{
		DocID:        docID,
		FriendlyName: friendly,
		ConstructedName: "RPT.00015933.0000000000000000." +
			pub.Format("20060102") + ".153950829." + friendly + ".xlsx",
		PublishDate:  pub,
		Period:       Period{Year: year, Month: month},
		Extension:    "xlsx",
		ReportTypeID: ReportTypeID,
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// bytesReader avoids importing bytes into every test file.
func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
