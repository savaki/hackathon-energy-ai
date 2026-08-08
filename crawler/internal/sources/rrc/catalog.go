package rrc

// This file is the durable record of the 2026-08-08 reconnaissance of RRC's
// public data surfaces. Every UUID, format label and dead end below was
// verified live on that date; without a written record the next person plans a
// crawl around the interactive query site and walks straight into its robots
// blanket block.

// VerificationDate is when every live claim in this package was confirmed.
const VerificationDate = "2026-08-08"

// Verified endpoint constants. The datasets index is the robots-allowed page
// that names every GoAnywhere bulk-download link; the TPMS layer is the public
// ArcGIS feature layer behind the RRC pipeline viewer.
const (
	// DefaultDatasetsIndexURL lists every bulk dataset with its GoAnywhere
	// public-link UUID. On www.rrc.texas.gov, whose robots.txt is an empty 200
	// (unrestricted).
	DefaultDatasetsIndexURL = "https://www.rrc.texas.gov/resource-center/research/data-sets-available-for-download/"
	// DefaultDailyPermitsLinkURL is the GoAnywhere public link for "Drilling
	// Permit Master and Trailer - Daily File (Includes Latitudes and
	// Longitudes)". Kept as a fallback for when the index page is temporarily
	// unreadable; discovery prefers the label lookup so a rotated UUID heals
	// itself.
	DefaultDailyPermitsLinkURL = "https://mft.rrc.texas.gov/link/5f07cc72-2e79-4df8-ade1-9aeb792e03fc"
	// DailyPermitsFilename is the current daily export inside that link's
	// GoDrive listing (658 KB on the verification date, modified that morning;
	// the listing also carries daf420.dat.<year> archives back to 2018).
	DailyPermitsFilename = "daf420.dat"
	// DailyPermitsLabel is the row label on the datasets index that names the
	// daily file. Discovery matches on this, not the UUID.
	DailyPermitsLabel = "Drilling Permit Master and Trailer - Daily File (Includes Latitudes and Longitudes)"
	// DefaultTPMSQueryURL is the query endpoint of the Texas Pipeline Mapping
	// System feature layer (esriGeometryPolyline, maxRecordCount 1000,
	// supportsPagination). gis.rrc.texas.gov serves no robots.txt (302 to a
	// 404), so it is unrestricted per RFC 9309 §2.3.1.3.
	DefaultTPMSQueryURL = "https://gis.rrc.texas.gov/server/rest/services/rrc_public/tpms/MapServer/0/query"
)

// BulkDataset records one row of the datasets index: the human label, the
// GoAnywhere public-link UUID behind it, and the transport format its link
// text advertises. This is the label → UUID map from the 2026-08-08 crawl of
// [DefaultDatasetsIndexURL]; UUIDs are stable identifiers of the share, not of
// a file version.
type BulkDataset struct {
	Label  string
	UUID   string
	Format string
}

// KnownBulkDatasets is the complete verified catalog of GoAnywhere bulk links
// relevant to origination, plus their formats. Datasets this package does not
// crawl are listed anyway: the finding that they exist (or are EBCDIC) cost an
// afternoon and must survive.
var KnownBulkDatasets = []BulkDataset{
	{Label: "Drilling Permit Master", UUID: "e99fbe81-40cd-4a79-b992-9fc71d0f06d4", Format: "ASCII"},
	{Label: "Drilling Permit Master and Trailer", UUID: "beeeab0c-7d07-4111-af88-783c93677b2c", Format: "ASCII"},
	{Label: "Drilling Permit Master and Trailer - Daily File (Includes Latitudes and Longitudes)", UUID: "5f07cc72-2e79-4df8-ade1-9aeb792e03fc", Format: "ASCII"},
	{Label: "Drilling Permit Master and Trailer - End of Month File (Includes Latitudes and Longitudes)", UUID: "f5dfea9c-bb39-4a5e-a44e-fb522e088cba", Format: "ASCII"},
	{Label: "Drilling Permits Pending Approval (Includes Latitudes and Longitudes)", UUID: "0ad92a65-4212-49a1-98a7-d667a55fb497", Format: "ASCII"},
	{Label: "Horizontal Drilling Permits", UUID: "c725637f-6748-47b9-ad74-e0396879d88b", Format: "ASCII"},
	{Label: "P5 Organization", UUID: "04652169-eed6-4396-9019-2e270e790f6c", Format: "ASCII"},
	{Label: "R3 Gas Processing Plants", UUID: "14d6c77f-a330-4dd8-b9ff-f7eccac44fcb", Format: "EBCDIC"},
	{Label: "Gas Well Status (26 Month G-10)", UUID: "1363c373-fe71-4044-aa23-3c90cd162ff9", Format: "EBCDIC"},
	{Label: "Statewide Production Data Gas", UUID: "22b56e60-e700-4ee0-a718-9a4bb690f3c8", Format: "EBCDIC"},
	{Label: "Production Data Query Dump", UUID: "1f5ddb8d-329a-4459-b7f8-177b4f5ee60d", Format: "CSV"},
	{Label: "Pipeline Layers by County", UUID: "c7cbab0c-afe2-4f6f-91ae-e6ed7d3a7ab6", Format: "Shapefile"},
	{Label: "ST-1 Application Report", UUID: "cd6842db-a690-432b-94b7-df10a0b44166", Format: "CSV"},
}

// UnavailableSource records an RRC surface that was investigated and found
// unusable, together with why. It exists so the finding survives; the pattern
// follows conferences.KnownUnavailable.
type UnavailableSource struct {
	// Name is the human name of the surface.
	Name string `json:"name"`
	// URL is what was attempted.
	URL string `json:"url"`
	// Reason is why it cannot be crawled (or is not worth crawling).
	Reason string `json:"reason"`
	// Blocker classifies the obstacle: "robots" is a publisher's stated
	// exclusion and is binding here; "format" means the bytes are readable but
	// not parseable with reasonable effort; "absent" means the dataset does
	// not exist where documentation implies it does.
	Blocker string `json:"blocker"`
	// VerifiedOn is the date the finding was confirmed, ISO 8601.
	VerifiedOn string `json:"verified_on"`
}

// KnownUnavailable lists the RRC surfaces that look useful and cannot (or
// should not) be crawled, verified on [VerificationDate].
var KnownUnavailable = []UnavailableSource{
	{
		Name:       "RRC drilling permit query UI",
		URL:        "https://webapps.rrc.texas.gov/DP/initializePublicQueryAction.do",
		Reason:     "webapps.rrc.texas.gov serves \"User-agent: * / Disallow: /\" — a blanket robots block over the whole interactive query host. The bulk files on mft.rrc.texas.gov carry the same data and are unrestricted. Never fetch from webapps.rrc.texas.gov.",
		Blocker:    "robots",
		VerifiedOn: VerificationDate,
	},
	{
		Name:       "Statewide production, gas ledgers, well status, R-3 plants (mainframe bulk files)",
		URL:        "https://www.rrc.texas.gov/resource-center/research/data-sets-available-for-download/",
		Reason:     "The production ledgers, 26-month well-status files, statewide well databases and R-3 gas-plant file are published only as EBCDIC tape images with COBOL COMP fields. Parseable in principle, not with reasonable effort; the ASCII drilling-permit files carry the origination signal without them.",
		Blocker:    "format",
		VerifiedOn: VerificationDate,
	},
	{
		Name:       "T-4 pipeline permit bulk file",
		URL:        "https://www.rrc.texas.gov/resource-center/research/data-sets-available-for-download/",
		Reason:     "No bulk T-4 pipeline-permit dataset exists on the datasets index. The T-4 signal is reachable instead through the TPMS ArcGIS layer on gis.rrc.texas.gov, which carries T4PERMIT, operator, commodity, status and county per segment; that is what rrc.pipelines crawls.",
		Blocker:    "absent",
		VerifiedOn: VerificationDate,
	},
	{
		Name:       "Drilling Permits Pending Approval (Includes Latitudes and Longitudes)",
		URL:        "https://mft.rrc.texas.gov/link/0ad92a65-4212-49a1-98a7-d667a55fb497",
		Reason:     "The share works but its GoDrive listing holds thousands of twice-daily snapshot files (dp_drilling_permit_pending_<timestamp>.txt) paginated 250 rows per JSF page, oldest first. Finding \"the latest\" requires walking the pagination postbacks. The daily master file already carries pending permits (status flag P) with the same fields, so this share adds churn, not signal.",
		Blocker:    "format",
		VerifiedOn: VerificationDate,
	},
}
