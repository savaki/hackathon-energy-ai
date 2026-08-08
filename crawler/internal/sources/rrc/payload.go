package rrc

import "time"

// DrillingPermit is the payload for one W-1 drilling-permit application in
// [DatasetDrillingPermits]. One concrete payload type per dataset — the
// envelope contract depends on it.
//
// Every field is parsed from the daily master file (OGA049M layout); a zero
// time or empty string means the source left the field blank, never that
// parsing failed.
type DrillingPermit struct {
	// StatusNumber is the DA-STATUS-NUMBER, the application's primary key at
	// the RRC and the natural key of this dataset.
	StatusNumber string `json:"status_number"`
	// PermitNumber is the drilling permit number (DA-PERMIT). Equal to
	// StatusNumber in current filings; kept separately because the source
	// models them separately.
	PermitNumber string `json:"permit_number,omitempty"`
	// APINumber is the API well number as "42-CCC-NNNNN" (42 is Texas).
	// Empty when the source stores zero.
	APINumber string `json:"api_number,omitempty"`

	// CountyCode is the RRC's 3-digit county code (matches the TX FIPS county
	// code: 001 = Anderson). District is the RRC oil & gas district.
	CountyCode string `json:"county_code"`
	District   string `json:"district"`

	LeaseName  string `json:"lease_name"`
	WellNumber string `json:"well_number,omitempty"`

	OperatorNumber string `json:"operator_number"`
	OperatorName   string `json:"operator_name"`

	// Status is the application status code (P/A/W/D/E/C/O/X/Z); StatusText
	// is its decoded meaning, e.g. "approved".
	Status     string `json:"status"`
	StatusText string `json:"status_text,omitempty"`

	// TypeApplication is the W-1 application type code; TypeApplicationText
	// decodes it ("drill new well", "drill horizontal", ...).
	TypeApplication     string `json:"type_application,omitempty"`
	TypeApplicationText string `json:"type_application_text,omitempty"`

	// AppReceived is when the RRC received the application — the earliest
	// date in the record and the origination signal. Issued/Amended/Extended/
	// Expired track the permit lifecycle; Spud is when drilling began.
	AppReceived time.Time `json:"app_received,omitzero"`
	Issued      time.Time `json:"issued,omitzero"`
	Amended     time.Time `json:"amended,omitzero"`
	Extended    time.Time `json:"extended,omitzero"`
	Spud        time.Time `json:"spud,omitzero"`
	Expired     time.Time `json:"expired,omitzero"`

	// TotalDepthFt is the permitted total depth in feet.
	TotalDepthFt int `json:"total_depth_ft,omitempty"`
	// Horizontal, Directional and Sidetrack are the wellbore-profile flags.
	Horizontal  bool `json:"horizontal,omitempty"`
	Directional bool `json:"directional,omitempty"`
	Sidetrack   bool `json:"sidetrack,omitempty"`

	// SurfaceAcres is the lease acreage; the distance fields locate the site
	// relative to the nearest town, which is often the only human-readable
	// location an early filing has.
	SurfaceAcres      float64 `json:"surface_acres,omitempty"`
	MilesFromCity     float64 `json:"miles_from_city,omitempty"`
	DirectionFromCity string  `json:"direction_from_city,omitempty"`
	NearestCity       string  `json:"nearest_city,omitempty"`

	// Fields lists the RRC fields the permit proposes to complete in, with
	// the proposed well type per field. GasWell is true when any of them
	// proposes a gas (or oil & gas) completion — the gas-to-power signal.
	Fields  []PermitField `json:"fields,omitempty"`
	GasWell bool          `json:"gas_well,omitempty"`

	// Surface and bottom-hole coordinates from the RRC GIS system (NAD27).
	// Zero means the type-14/15 record was absent or blank.
	SurfaceLat float64 `json:"surface_lat,omitempty"`
	SurfaceLon float64 `json:"surface_lon,omitempty"`
	BottomLat  float64 `json:"bottom_lat,omitempty"`
	BottomLon  float64 `json:"bottom_lon,omitempty"`
}

// PermitField is one proposed field completion on a drilling permit.
type PermitField struct {
	// FieldNumber is the RRC's 8-digit field identifier.
	FieldNumber string `json:"field_number"`
	// WellCode is the proposed completion type code (O/G/B/...); WellCodeText
	// decodes the common ones.
	WellCode     string `json:"well_code,omitempty"`
	WellCodeText string `json:"well_code_text,omitempty"`
}

// PipelineSegment is the payload for one TPMS pipeline segment in
// [DatasetPipelines]. Attributes are reproduced as the layer publishes them;
// codes are kept raw because the RRC publishes no authoritative decode table
// for this layer.
type PipelineSegment struct {
	// TPMSID is the segment's identifier in the Texas Pipeline Mapping System
	// and the natural key of this dataset (spot-verified unique, never null).
	TPMSID int64 `json:"tpms_id"`
	// T4Permit is the operator's T-4 pipeline permit number.
	T4Permit string `json:"t4_permit,omitempty"`

	OperatorName string `json:"operator_name,omitempty"`
	// P5Number joins to the operator's P-5 organization filing.
	P5Number string `json:"p5_number,omitempty"`

	SystemName    string `json:"system_name,omitempty"`
	SubsystemName string `json:"subsystem_name,omitempty"`

	// Commodity is the COMMODITY1 code (NGG = gas gathering, NGT = gas
	// transmission, CRL = crude lines, HVL = highly volatile liquids, ...);
	// CommodityDesc is the layer's free-text description.
	Commodity     string `json:"commodity,omitempty"`
	CommodityDesc string `json:"commodity_desc,omitempty"`

	// DiameterInches is the nominal pipe diameter.
	DiameterInches float64 `json:"diameter_inches,omitempty"`
	// StatusCode is the raw segment status (observed values: I in service,
	// B, R). SystemType, Interstate and CommonCarrier are raw single-letter
	// codes from the layer.
	StatusCode    string `json:"status_code,omitempty"`
	SystemType    string `json:"system_type,omitempty"`
	Interstate    string `json:"interstate,omitempty"`
	CommonCarrier string `json:"common_carrier,omitempty"`

	// CountyCode is the 3-digit county code the segment crosses.
	CountyCode string `json:"county_code,omitempty"`
	// Miles is the segment length in miles (Albers equal-area measure).
	Miles float64 `json:"miles,omitempty"`

	// ModifiedAt is the layer's MODDATE — when the RRC last edited the
	// segment. It is the dataset's only change signal and this record's
	// ObservedAt.
	ModifiedAt time.Time `json:"modified_at,omitzero"`

	// PipelinePermitID, SystemID, SubsystemID and SegmentID are the RRC's
	// internal identifiers, kept for joining future datasets.
	PipelinePermitID int64 `json:"pipeline_permit_id,omitempty"`
	SystemID         int64 `json:"system_id,omitempty"`
	SubsystemID      int64 `json:"subsystem_id,omitempty"`
	SegmentID        int64 `json:"segment_id,omitempty"`
}

// IsGas reports whether the segment carries natural gas in any form. The
// commodity codes were enumerated live from the layer on 2026-08-08: NGG
// (gas gathering, 361k segments), NGT (gas transmission, 57k), NFG (full well
// stream, 10k), NGZ and OGT round out the gas family.
func (p PipelineSegment) IsGas() bool {
	switch p.Commodity {
	case "NGG", "NGT", "NFG", "NGZ", "OGT":
		return true
	}
	return false
}

// statusText decodes the W-1 application status flag.
func statusText(code string) string {
	switch code {
	case "P":
		return "pending approval"
	case "A":
		return "approved"
	case "W":
		return "withdrawn"
	case "D":
		return "dismissed"
	case "E":
		return "denied"
	case "C":
		return "closed"
	case "O":
		return "other"
	case "X":
		return "deleted"
	case "Z":
		return "cancelled"
	}
	return ""
}

// typeApplicationText decodes the W-1 application type (OGA049M data
// dictionary).
func typeApplicationText(code string) string {
	switch code {
	case "01":
		return "drill new well"
	case "02":
		return "deepen below casing"
	case "03":
		return "deepen within casing"
	case "04":
		return "plug back"
	case "05":
		return "other"
	case "06":
		return "amended drill"
	case "07":
		return "re-enter"
	case "08":
		return "sidetrack"
	case "09":
		return "field transfer"
	case "10":
		return "amended prior to 1977"
	case "11":
		return "drill directional sidetrack"
	case "12":
		return "drill horizontal"
	case "13":
		return "sidetrack horizontal"
	case "14":
		return "recompletion"
	case "15":
		return "reclass"
	}
	return ""
}

// wellCodeText decodes the proposed-completion well codes that matter for
// origination; rarer codes are passed through raw with no text.
func wellCodeText(code string) string {
	switch code {
	case "O":
		return "oil"
	case "G":
		return "gas"
	case "B":
		return "oil and gas"
	case "D":
		return "saltwater disposal"
	case "I":
		return "saltwater injection"
	case "M":
		return "underground storage"
	case "N":
		return "gas storage"
	case "V":
		return "water supply"
	}
	return ""
}
