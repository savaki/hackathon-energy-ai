package ferc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/delimited"
	"github.com/matt/energy-crawler/internal/parse/field"
)

// Column names, as published by FERC. They are exported so the CLI can report
// a schema drift against the exact string this package looks for.
const (
	// Form 556, shared across the three tables.
	ColForm556ID    = "Form556_ID"
	ColSubmissionID = "Submission_ID"
	ColDocketNumber = "Docket_Number"
	ColFacilityName = "Facility_Name"
	ColSequence     = "Sequence"

	// Form 556 direct ownership.
	ColDirectOwnerName = "Direct_Owner_Name"
	ColUtility         = "Utility"
	ColPercentEquity   = "Percent_Equity"

	// Form 556 upstream ownership.
	ColUpstreamOwnerName    = "Upstream_Owner_Name"
	ColUpstreamPercentEquit = "Upstream_Percent_Equity"

	// Form 556 main table.
	ColApplicantName = "Applicant_Name"

	// MBR entities to entities.
	ColReportingEntityCID  = "Reporting_Entity_CID"
	ColReportingEntityName = "Reporting_Entity_Name"
	ColReportableEntityID  = "Reportable_Entity_ID"
	ColReportableEntityNam = "Reportable_Entity_Name"
	ColReportableIDTypeCD  = "Reportable_Entity_ID_Type_CD"
	ColRelationshipStart   = "Relationship_Start_Date"
	ColRelationshipEnd     = "Relationship_End_Date"
	ColUtilityID           = "Utility_ID"
	ColUtilityName         = "Utility_Name"

	// MBR entities to generation assets. EIA_Plant_Code is the cross-domain
	// join key to EIA-860M.
	ColEIAPlantCode     = "EIA_Plant_Code"
	ColEIAGeneratorID   = "EIA_Generator_ID"
	ColEIAUnitCode      = "EIA_Unit_Code"
	ColEntityID         = "Entity_ID"
	ColEntityName       = "Entity_Name"
	ColRelationshipType = "Relationship_Type"
	ColAmount           = "Amount"

	// CID listing.
	ColOrganizationName = "Organization_Name"
	ColCID              = "CID"
	ColProgram          = "Program"
	ColAddress          = "Address"
)

// ParseWarning reports a row that could not be fully converted. Parsing
// continues: one malformed row must not discard a 221,341-row export.
type ParseWarning struct {
	Row     int    `json:"row"`
	Column  string `json:"column,omitempty"`
	Message string `json:"message"`
}

func (w ParseWarning) String() string {
	if w.Column == "" {
		return fmt.Sprintf("row %d: %s", w.Row, w.Message)
	}
	return fmt.Sprintf("row %d, column %q: %s", w.Row, w.Column, w.Message)
}

// ParseResult is the output of parsing one FERC export.
type ParseResult struct {
	// Edges are the ownership relationships found.
	Edges []OwnershipEdge
	// Companies are CID-listing rows, present only for that dataset.
	Companies []Company
	// Facilities are Form 556 main-table rows, present only for that dataset.
	Facilities []Facility
	// Warnings are per-row conversion problems.
	Warnings []ParseWarning
	// Rows is how many data rows were read.
	Rows int
}

// Company is one row of the CID listing: FERC's company identifier registry.
type Company struct {
	OrganizationName string `json:"organization_name"`
	EntityKey        string `json:"entity_key"`
	CID              string `json:"cid"`
	Program          string `json:"program,omitempty"`
	Address          string `json:"address,omitempty"`
	SourceDataset    string `json:"source_dataset"`
	SourceRow        int    `json:"source_row"`
}

// NaturalKey identifies a company row.
func (c Company) NaturalKey() []string { return []string{c.SourceDataset, c.CID, c.EntityKey} }

// Facility is one row of the Form 556 main table, reduced to the fields that
// matter for matching a filing to a physical project.
type Facility struct {
	DocketNumber           string   `json:"docket_number"`
	ApplicantName          string   `json:"applicant_name,omitempty"`
	ApplicantKey           string   `json:"applicant_key,omitempty"`
	FacilityName           string   `json:"facility_name,omitempty"`
	Latitude               *float64 `json:"latitude,omitempty"`
	Longitude              *float64 `json:"longitude,omitempty"`
	FacilityCounty         string   `json:"facility_county,omitempty"`
	FacilityState          string   `json:"facility_state,omitempty"`
	InterconnectingUtility string   `json:"interconnecting_utility,omitempty"`
	OutputPurchaser        string   `json:"output_purchaser,omitempty"`
	MaxNetPowerCapacityMW  *float64 `json:"max_net_power_capacity_mw,omitempty"`
	OwnerChange            string   `json:"owner_change,omitempty"`
	LastKnownDocketNumber  string   `json:"last_known_docket_number,omitempty"`
	Coverage               Coverage `json:"coverage"`
	SourceDataset          string   `json:"source_dataset"`
	SourceRow              int      `json:"source_row"`
}

// NaturalKey identifies a facility row.
func (f Facility) NaturalKey() []string {
	return []string{f.SourceDataset, f.DocketNumber, NormalizeEntity(f.FacilityName)}
}

// ParseDataset decodes one FERC CSV export into typed records.
//
// The dataset key selects the row mapping; see [DatasetSpec.Key]. Column names
// are matched leniently — FERC exports have been seen with and without a byte
// order mark and with case differences — but a missing required column is a
// hard error naming both what was wanted and what was found, because silently
// emitting zero edges from a 221,341-row file is the failure mode that goes
// unnoticed for a month.
func ParseDataset(datasetKey string, body []byte) (*ParseResult, error) {
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '{' {
		return parseJSONDataset(datasetKey, trimmed)
	}
	r, err := delimited.NewCSVReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("ferc: opening %s export: %w", datasetKey, err)
	}
	header := r.Header()
	res := &ParseResult{}

	required, ok := requiredColumns[datasetKey]
	if !ok {
		return nil, fmt.Errorf("ferc: no parser for dataset %q", datasetKey)
	}
	if err := requireColumns(datasetKey, header, required); err != nil {
		return nil, err
	}

	for r.Next() {
		res.consumeRow(datasetKey, r.Record().Map())
	}
	if err := r.Err(); err != nil {
		return nil, fmt.Errorf("ferc: reading %s export: %w", datasetKey, err)
	}
	for _, w := range r.Warnings() {
		res.Warnings = append(res.Warnings, ParseWarning{Row: w.Line, Message: w.Message})
	}
	return res, nil
}

// parseJSONDataset decodes the current /data/ endpoint response. FERC returns
// all rows under row_data; the older CSV path is retained above for replaying
// already-stored exports and fixtures.
func parseJSONDataset(datasetKey string, body []byte) (*ParseResult, error) {
	var payload struct {
		RowData []map[string]any `json:"row_data"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		return nil, fmt.Errorf("ferc: decoding %s data response: %w", datasetKey, err)
	}
	headerSet := map[string]bool{}
	for _, raw := range payload.RowData {
		for key := range raw {
			headerSet[key] = true
		}
	}
	header := make([]string, 0, len(headerSet))
	for key := range headerSet {
		header = append(header, key)
	}
	required, ok := requiredColumns[datasetKey]
	if !ok {
		return nil, fmt.Errorf("ferc: no parser for dataset %q", datasetKey)
	}
	if err := requireColumns(datasetKey, header, required); err != nil {
		return nil, err
	}
	res := &ParseResult{}
	for _, raw := range payload.RowData {
		row := make(map[string]string, len(raw))
		for key, value := range raw {
			switch v := value.(type) {
			case nil:
				row[key] = ""
			case string:
				row[key] = v
			case json.Number:
				row[key] = v.String()
			default:
				row[key] = fmt.Sprint(v)
			}
		}
		res.consumeRow(datasetKey, row)
	}
	return res, nil
}

func (r *ParseResult) consumeRow(datasetKey string, row map[string]string) {
	r.Rows++
	switch datasetKey {
	case SpecForm556Direct.Key:
		r.appendEdge(directOwnershipEdge(row, r.Rows))
	case SpecForm556Upstream.Key:
		r.appendEdge(upstreamOwnershipEdge(row, r.Rows))
	case SpecMBREntitiesToEntities.Key:
		r.appendEdge(mbrEntityEdge(row, r.Rows))
	case SpecMBREntitiesToGenAssets.Key:
		r.appendEdge(mbrGenAssetEdge(row, r.Rows))
	case SpecCIDListing.Key:
		r.Companies = append(r.Companies, companyRow(row, r.Rows))
	case SpecForm556Main.Key:
		r.Facilities = append(r.Facilities, facilityRow(row, r.Rows))
	}
}

// requiredColumns lists the columns each parser cannot work without.
var requiredColumns = map[string][]string{
	SpecForm556Direct.Key:          {ColDocketNumber, ColDirectOwnerName},
	SpecForm556Upstream.Key:        {ColDocketNumber, ColUpstreamOwnerName, ColSequence},
	SpecMBREntitiesToEntities.Key:  {ColReportingEntityName, ColReportableEntityNam},
	SpecMBREntitiesToGenAssets.Key: {ColEntityName, ColEIAPlantCode},
	SpecCIDListing.Key:             {ColOrganizationName, ColCID},
	SpecForm556Main.Key:            {ColDocketNumber},
}

func requireColumns(datasetKey string, header, required []string) error {
	present := make(map[string]bool, len(header))
	for _, h := range header {
		present[field.Key(h)] = true
	}
	var missing []string
	for _, c := range required {
		if !present[field.Key(c)] {
			missing = append(missing, c)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("ferc: %s export is missing required column(s) %s; the header is %s",
		datasetKey, quoteJoin(missing), quoteJoin(header))
}

// appendEdge keeps an edge only when both endpoints resolved. A dropped row is
// recorded as a warning so a systematically broken export is visible rather
// than merely producing fewer edges than expected.
func (r *ParseResult) appendEdge(e OwnershipEdge, ok bool) {
	if ok {
		r.Edges = append(r.Edges, e)
		return
	}
	r.Warnings = append(r.Warnings, ParseWarning{
		Row:     e.SourceRow,
		Message: "dropped: an ownership edge needs both an owner and an owned entity",
	})
}

// directOwnershipEdge maps a Form 556 direct-ownership row.
//
// Direction: the named owner owns the facility, identified by its docket. The
// facility rather than its name is the child, because two facilities can share
// a name and the docket cannot.
func directOwnershipEdge(row map[string]string, n int) (OwnershipEdge, bool) {
	owner := field.Norm(row[ColDirectOwnerName])
	docket := field.Norm(row[ColDocketNumber])
	facility := field.Norm(row[ColFacilityName])
	owned := facility
	if owned == "" {
		owned = docket
	}
	e := OwnershipEdge{
		Owned:         owned,
		Owner:         owner,
		OwnedKey:      NormalizeEntity(owned),
		OwnerKey:      NormalizeEntity(owner),
		Kind:          EdgeDirectOwnership,
		Regime:        RegimeForm556,
		SourceDataset: SpecForm556Direct.Key,
		Weighted:      true,
		Sequence:      intOrZero(row[ColSequence]),
		DocketNumber:  docket,
		FacilityName:  facility,
		PercentEquity: percent(row[ColPercentEquity]),
		IsUtility:     boolOrNil(row[ColUtility]),
		Coverage:      form556Coverage(SpecForm556Direct.Key),
		SourceRow:     n,
	}
	return e, e.Valid()
}

// upstreamOwnershipEdge maps a Form 556 upstream-ownership row.
//
// The Sequence column is what makes the flat export a chain: ordering a
// filing's rows by it reconstructs the multi-level ownership path, which
// averages about 4.7 hops.
func upstreamOwnershipEdge(row map[string]string, n int) (OwnershipEdge, bool) {
	owner := field.Norm(row[ColUpstreamOwnerName])
	docket := field.Norm(row[ColDocketNumber])
	facility := field.Norm(row[ColFacilityName])
	owned := facility
	if owned == "" {
		owned = docket
	}
	e := OwnershipEdge{
		Owned:         owned,
		Owner:         owner,
		OwnedKey:      NormalizeEntity(owned),
		OwnerKey:      NormalizeEntity(owner),
		Kind:          EdgeUpstreamOwnership,
		Regime:        RegimeForm556,
		SourceDataset: SpecForm556Upstream.Key,
		Weighted:      true,
		Sequence:      intOrZero(row[ColSequence]),
		DocketNumber:  docket,
		FacilityName:  facility,
		PercentEquity: percent(row[ColUpstreamPercentEquit]),
		Coverage:      form556Coverage(SpecForm556Upstream.Key),
		SourceRow:     n,
	}
	return e, e.Valid()
}

// mbrEntityEdge maps an MBR entities-to-entities row.
//
// PercentEquity is left nil and Weighted is false, unconditionally. MBR
// publishes no ownership percentages — verified against the Order 860 data
// dictionary — so there is no value to read and nothing may be inferred. If a
// future MBR release adds one, that is a deliberate change here, not a silent
// promotion of an affiliation to an equity share.
func mbrEntityEdge(row map[string]string, n int) (OwnershipEdge, bool) {
	owner := field.Norm(row[ColReportingEntityName])
	owned := field.Norm(row[ColReportableEntityNam])
	e := OwnershipEdge{
		Owned:             owned,
		Owner:             owner,
		OwnedKey:          NormalizeEntity(owned),
		OwnerKey:          NormalizeEntity(owner),
		Kind:              EdgeAffiliation,
		Regime:            RegimeMBR,
		SourceDataset:     SpecMBREntitiesToEntities.Key,
		Weighted:          false,
		PercentEquity:     nil, // MBR has no percentages. Do not populate.
		CID:               field.Norm(row[ColReportingEntityCID]),
		RelationshipType:  field.Norm(row[ColReportableIDTypeCD]),
		RelationshipStart: field.Norm(row[ColRelationshipStart]),
		RelationshipEnd:   field.Norm(row[ColRelationshipEnd]),
		Coverage:          mbrCoverage(SpecMBREntitiesToEntities.Key),
		SourceRow:         n,
	}
	return e, e.Valid()
}

// mbrGenAssetEdge maps an MBR entities-to-generation-assets row.
//
// This is where the corporate graph meets physical plant: EIA_Plant_Code is the
// join to EIA-860M, and through it to coordinates. The Amount column is
// capacity, not an ownership share, so it is deliberately not read as a weight.
func mbrGenAssetEdge(row map[string]string, n int) (OwnershipEdge, bool) {
	owner := field.Norm(row[ColEntityName])
	plant := field.Norm(row[ColEIAPlantCode])
	gen := field.Norm(row[ColEIAGeneratorID])
	owned := strings.TrimSpace("EIA plant " + plant + " unit " + gen)
	e := OwnershipEdge{
		Owned:            owned,
		Owner:            owner,
		OwnedKey:         NormalizeEntity(owned),
		OwnerKey:         NormalizeEntity(owner),
		Kind:             EdgeGenerationAsset,
		Regime:           RegimeMBR,
		SourceDataset:    SpecMBREntitiesToGenAssets.Key,
		Weighted:         false,
		PercentEquity:    nil, // Amount is capacity, not equity. Do not map it.
		CID:              field.Norm(row[ColEntityID]),
		EIAPlantCode:     plant,
		EIAGeneratorID:   gen,
		EIAUnitCode:      field.Norm(row[ColEIAUnitCode]),
		RelationshipType: field.Norm(row[ColRelationshipType]),
		Coverage:         mbrCoverage(SpecMBREntitiesToGenAssets.Key),
		SourceRow:        n,
	}
	if plant == "" {
		return e, false
	}
	return e, e.Valid()
}

func companyRow(row map[string]string, n int) Company {
	name := field.Norm(row[ColOrganizationName])
	return Company{
		OrganizationName: name,
		EntityKey:        NormalizeEntity(name),
		CID:              field.Norm(row[ColCID]),
		Program:          field.Norm(row[ColProgram]),
		Address:          field.Norm(row[ColAddress]),
		SourceDataset:    SpecCIDListing.Key,
		SourceRow:        n,
	}
}

func facilityRow(row map[string]string, n int) Facility {
	name := field.Norm(row[ColApplicantName])
	return Facility{
		DocketNumber:           field.Norm(row[ColDocketNumber]),
		ApplicantName:          name,
		ApplicantKey:           NormalizeEntity(name),
		FacilityName:           field.Norm(row[ColFacilityName]),
		Latitude:               coordinate(row["Latitude"], 90),
		Longitude:              coordinate(row["Longitude"], 180),
		FacilityCounty:         field.Norm(row["Facility_County"]),
		FacilityState:          field.Norm(row["Facility_State"]),
		InterconnectingUtility: field.Norm(row["Interconnecting_Utility"]),
		OutputPurchaser:        field.Norm(row["Output_Purchaser"]),
		MaxNetPowerCapacityMW:  numeric(row["MaxNetPwr_Capacity"]),
		OwnerChange:            field.Norm(row["Owner_Change"]),
		LastKnownDocketNumber:  field.Norm(row["Last_Known_Docket_Number"]),
		Coverage:               form556Coverage(SpecForm556Main.Key),
		SourceDataset:          SpecForm556Main.Key,
		SourceRow:              n,
	}
}

// percent reads an equity percentage.
//
// It returns nil for a blank cell, which is common and meaningful: Form 556's
// line 5b threshold means an owner can be named with no percentage attached.
// A value outside 0..100 is rejected as nil rather than clamped, because a
// clamped weight silently corrupts a cumulative ownership calculation.
func percent(s string) *float64 {
	v := numeric(s)
	if v == nil || *v < 0 || *v > 100 {
		return nil
	}
	return v
}

// nullTokens are values FERC writes to mean "no value" in a numeric column.
// They are not caught by field.Empty and field.Float parses at least "None" as
// zero, which would turn "capacity not stated" into "capacity is zero MW".
var nullTokens = map[string]bool{
	"none": true, "n/a": true, "na": true, "null": true,
	"unknown": true, "not applicable": true, "-": true, "--": true,
}

func numeric(s string) *float64 {
	if field.Empty(s) || nullTokens[strings.ToLower(field.Norm(s))] {
		return nil
	}
	v, err := field.Float(s)
	if err != nil {
		return nil
	}
	return &v
}

func coordinate(s string, limit float64) *float64 {
	v := numeric(s)
	if v == nil || *v < -limit || *v > limit || (*v == 0) {
		return nil
	}
	return v
}

func intOrZero(s string) int {
	if field.Empty(s) {
		return 0
	}
	v, err := field.Int(s)
	if err != nil {
		return 0
	}
	return int(v)
}

// boolOrNil reads a yes/no flag, returning nil for a blank so that "not stated"
// stays distinguishable from "no".
func boolOrNil(s string) *bool {
	if field.Empty(s) {
		return nil
	}
	v, err := field.Bool(s)
	if err != nil {
		return nil
	}
	return &v
}
