package municipal

// VerificationDate is when every live claim in this package was confirmed.
// These are perishable facts.
const VerificationDate = "2026-08-08"

// FieldMap names the columns of one Socrata dataset that carry each concept
// this crawler models. Cities agree on the concepts and disagree on the
// spelling, so the mapping lives in data rather than in code: adding a city is
// a catalog entry, not a new parser.
//
// PermitNumber and AppliedDate are required — the first is the natural key,
// the second is the incremental cursor. Everything else is optional; an empty
// name means the dataset does not publish that concept and the payload field
// stays zero.
type FieldMap struct {
	// PermitNumber is the city's own permit identifier, unique within the
	// dataset. Part of the natural key.
	PermitNumber string
	// AppliedDate is the application date — the incremental cursor and the
	// preferred ObservedAt. It must be a Socrata calendar_date column so that
	// `>=` comparisons and ascending $order are well defined.
	AppliedDate string
	// IssueDate is when the permit was issued; the ObservedAt fallback.
	IssueDate string
	// ExpiresDate is when the permit lapses.
	ExpiresDate string

	PermitType     string
	PermitTypeDesc string
	PermitClass    string
	// PermitClassMapped is the coarse residential/commercial rollup the
	// CommercialFilter keys on.
	PermitClassMapped string
	WorkClass         string
	Description       string
	// ProjectName is the dataset's project or location label. On Austin the
	// column *labelled* "Project Name" is the field `permit_location`; there
	// is no `project_name` field, which is exactly the kind of trap this
	// mapping exists to record.
	ProjectName string
	Status      string

	// TotalValuation, BuildingValuation and ElectricalValuation are dollar
	// figures. ElectricalValuation is the interesting one: a huge electrical
	// valuation on a "shell building" description is an energy signal the
	// free text does not carry.
	TotalValuation      string
	BuildingValuation   string
	ElectricalValuation string

	Latitude  string
	Longitude string

	Address     string
	AddressCity string
	Zip         string

	ContractorCompany string
	ContractorTrade   string
	ApplicantOrg      string

	// Link is a URL column pointing at the city's own permit page — the
	// "here is the filing" pointer. Socrata serves url columns as objects
	// ({"url": ...}); the decoder unwraps them.
	Link string
}

// DatasetEntry describes one Socrata permit dataset: where it lives, whose it
// is, how to select the commercial subset, and how its columns map onto the
// shared payload.
type DatasetEntry struct {
	// Host is the Socrata domain, e.g. "data.austintexas.gov".
	Host string
	// DatasetID is the Socrata 4x4 identifier, e.g. "3syk-w9eu".
	DatasetID string
	// City is the issuing municipality, carried on every payload.
	City string
	// Name is the dataset's human title, for logs and manifests.
	Name string
	// CommercialFilter is a SoQL fragment selecting the non-residential
	// subset server-side. It is ANDed with the applieddate cursor clause.
	// Residential permits are noise — see the package documentation.
	CommercialFilter string
	// Fields maps this dataset's columns onto the shared payload.
	Fields FieldMap
}

// Key returns the catalog identifier for this dataset, "{host}/{4x4}". It is
// the checkpoint key and the job parameter that names a dataset, so it must be
// stable.
func (e DatasetEntry) Key() string { return e.Host + "/" + e.DatasetID }

// ResourceURL returns the SODA resource endpoint for this dataset.
func (e DatasetEntry) ResourceURL() string {
	return "https://" + e.Host + "/resource/" + e.DatasetID + ".json"
}

// AustinFields is the column mapping for Austin's Issued Construction Permits,
// read from the dataset's own column metadata on 2026-08-08 rather than
// assumed. The dataset has 70 non-computed columns; the ones not named here
// still travel in the payload's Raw map.
var AustinFields = FieldMap{
	PermitNumber:        "permit_number",
	AppliedDate:         "applieddate",
	IssueDate:           "issue_date",
	ExpiresDate:         "expiresdate",
	PermitType:          "permittype",
	PermitTypeDesc:      "permit_type_desc",
	PermitClass:         "permit_class",
	PermitClassMapped:   "permit_class_mapped",
	WorkClass:           "work_class",
	Description:         "description",
	ProjectName:         "permit_location",
	Status:              "status_current",
	TotalValuation:      "total_job_valuation",
	BuildingValuation:   "building_valuation",
	ElectricalValuation: "electrical_valuation",
	Latitude:            "latitude",
	Longitude:           "longitude",
	Address:             "original_address1",
	AddressCity:         "original_city",
	Zip:                 "original_zip",
	ContractorCompany:   "contractor_company_name",
	ContractorTrade:     "contractor_trade",
	ApplicantOrg:        "applicant_org",
	Link:                "link",
}

// Austin is the City of Austin's Issued Construction Permits dataset, verified
// live and current on 2026-08-08 (a permit issued 2026-08-07 was observed).
var Austin = DatasetEntry{
	Host:             "data.austintexas.gov",
	DatasetID:        "3syk-w9eu",
	City:             "Austin",
	Name:             "Issued Construction Permits",
	CommercialFilter: "permit_class_mapped='Commercial'",
	Fields:           AustinFields,
}

// Catalog lists every dataset this crawler sweeps. Adding a city is adding an
// entry here — host, 4x4, commercial filter, field mapping — and nothing else.
var Catalog = []DatasetEntry{Austin}

// LookupDataset resolves a catalog key ("{host}/{4x4}") to its entry.
func LookupDataset(key string) (DatasetEntry, bool) {
	for _, e := range Catalog {
		if e.Key() == key {
			return e, true
		}
	}
	return DatasetEntry{}, false
}

// UnavailableSource records a candidate dataset that was investigated and
// found unusable, together with why. Same rationale as the conferences
// package: every one of these looks promising from the outside, and without a
// written record the next person to plan a crawl rediscovers the same dead
// end.
type UnavailableSource struct {
	// Name is the human name of the source.
	Name string `json:"name"`
	// URL is what was attempted.
	URL string `json:"url"`
	// Reason is why it cannot be crawled through this package.
	Reason string `json:"reason"`
	// Blocker classifies the obstacle: "retired-dataset" means the Socrata
	// dataset exists but is no longer updated; "not-socrata" means the city's
	// portal is a different platform and would need its own crawler, not a
	// catalog entry.
	Blocker string `json:"blocker"`
	// VerifiedOn is the date the finding was confirmed, ISO 8601.
	VerifiedOn string `json:"verified_on"`
}

// KnownUnavailable lists the Texas metros that were probed on
// [VerificationDate] and did not pan out as Socrata catalog entries.
var KnownUnavailable = []UnavailableSource{
	{
		Name: "City of Dallas building permits",
		URL:  "https://www.dallasopendata.com/resource/e7gq-4sah.json",
		Reason: "e7gq-4sah is the only Dallas-native building-permit dataset and its own description " +
			"says it is historical and no longer updated — active permit tracking migrated to an Accela " +
			"citizen-access portal, which has no SODA API. The other 'Building Permits' hits in the Dallas " +
			"catalog search are federated datasets from Chicago, Seattle, Calgary and (recursively) this " +
			"package's own Austin dataset.",
		Blocker:    "retired-dataset",
		VerifiedOn: VerificationDate,
	},
	{
		Name: "City of San Antonio building permits",
		URL:  "https://data.sanantonio.gov/dataset/building-permits",
		Reason: "data.sanantonio.gov is a CKAN portal, not Socrata. A 'Building Permits' package exists " +
			"(CSV resources via the CKAN API), so the data is reachable — but through a different API " +
			"family that needs its own crawler, not a catalog entry here.",
		Blocker:    "not-socrata",
		VerifiedOn: VerificationDate,
	},
	{
		Name: "City of Fort Worth permits",
		URL:  "https://data.fortworthtexas.gov/",
		Reason: "data.fortworthtexas.gov answers 404 to both the Socrata catalog API and the CKAN action " +
			"API; the portal is neither platform (its robots.txt sets Crawl-delay: 60 and disallows /sites/ " +
			"and admin paths). No SODA endpoint exists to point this crawler at.",
		Blocker:    "not-socrata",
		VerifiedOn: VerificationDate,
	},
}
