package municipal_test

import (
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/municipal"
)

func TestCatalog_everyEntryIsCrawlable(t *testing.T) {
	t.Parallel()
	if len(municipal.Catalog) == 0 {
		t.Fatal("Catalog is empty; the crawler would seed nothing")
	}
	for _, e := range municipal.Catalog {
		if e.Host == "" || e.DatasetID == "" || e.City == "" {
			t.Errorf("entry %+v is missing identity fields", e)
		}
		if e.CommercialFilter == "" {
			t.Errorf("%s has no CommercialFilter; the sweep would ingest residential noise", e.Key())
		}
		if e.Fields.PermitNumber == "" {
			t.Errorf("%s has no PermitNumber column; rows could not be keyed", e.Key())
		}
		if e.Fields.AppliedDate == "" {
			t.Errorf("%s has no AppliedDate column; there is no incremental cursor", e.Key())
		}
		if want := e.Host + "/" + e.DatasetID; e.Key() != want {
			t.Errorf("Key() = %q, want %q", e.Key(), want)
		}
		if !strings.HasPrefix(e.ResourceURL(), "https://"+e.Host+"/resource/") {
			t.Errorf("ResourceURL() = %q is not a SODA resource path", e.ResourceURL())
		}
		got, ok := municipal.LookupDataset(e.Key())
		if !ok || got.DatasetID != e.DatasetID {
			t.Errorf("LookupDataset(%q) did not round-trip", e.Key())
		}
	}
}

func TestLookupDataset_unknown(t *testing.T) {
	t.Parallel()
	if _, ok := municipal.LookupDataset("example.com/zzzz-zzzz"); ok {
		t.Error("LookupDataset invented a dataset")
	}
}

// The findings are perishable facts; an entry without a reason and a date is
// a rumour, not a record.
func TestKnownUnavailable_findingsAreComplete(t *testing.T) {
	t.Parallel()
	if len(municipal.KnownUnavailable) == 0 {
		t.Fatal("KnownUnavailable is empty; the Dallas/San Antonio/Fort Worth probes were done and must be recorded")
	}
	for _, u := range municipal.KnownUnavailable {
		if u.Name == "" || u.URL == "" || u.Reason == "" || u.Blocker == "" {
			t.Errorf("incomplete finding: %+v", u)
		}
		if u.VerifiedOn != municipal.VerificationDate {
			t.Errorf("%s verified on %q, want %q", u.Name, u.VerifiedOn, municipal.VerificationDate)
		}
	}
}
