package fetchpipeline

import "google.golang.org/genai"

func nullable(s *genai.Schema) *genai.Schema {
	s.Nullable = boolPtr(true)
	return s
}

func boolPtr(v bool) *bool { return &v }

func object(properties map[string]*genai.Schema, required ...string) *genai.Schema {
	return &genai.Schema{Type: genai.TypeObject, Properties: properties, Required: required}
}

func stringArray() *genai.Schema {
	return &genai.Schema{Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeString}}
}

// EvaluationSchema is shared by the ADK agent and the OpenAI model adapter.
func EvaluationSchema() *genai.Schema {
	project := object(map[string]*genai.Schema{
		"canonical_name":    nullable(&genai.Schema{Type: genai.TypeString}),
		"aliases":           stringArray(),
		"developer":         nullable(&genai.Schema{Type: genai.TypeString}),
		"counterparty":      nullable(&genai.Schema{Type: genai.TypeString}),
		"counterparty_role": nullable(&genai.Schema{Type: genai.TypeString}),
		"amendment_ordinal": nullable(&genai.Schema{Type: genai.TypeInteger}),
		"phase":             nullable(&genai.Schema{Type: genai.TypeString}),
	}, "canonical_name", "aliases", "developer", "counterparty", "counterparty_role", "amendment_ordinal", "phase")

	location := object(map[string]*genai.Schema{
		"state":          nullable(&genai.Schema{Type: genai.TypeString}),
		"county":         nullable(&genai.Schema{Type: genai.TypeString}),
		"city":           nullable(&genai.Schema{Type: genai.TypeString}),
		"latitude":       nullable(&genai.Schema{Type: genai.TypeNumber}),
		"longitude":      nullable(&genai.Schema{Type: genai.TypeNumber}),
		"poi_substation": nullable(&genai.Schema{Type: genai.TypeString}),
	}, "state", "county", "city", "latitude", "longitude", "poi_substation")

	asset := object(map[string]*genai.Schema{
		"technology":         nullable(&genai.Schema{Type: genai.TypeString, Enum: []string{"solar_pv", "wind", "battery_storage", "gas_combined_cycle", "gas_turbine", "gas_engine", "gas_steam", "nuclear", "hydro", "geothermal", "biomass", "coal", "oil", "transmission", "gas_pipeline", "data_center", "industrial_load", "hybrid", "other"}}),
		"capacity_mw":        nullable(&genai.Schema{Type: genai.TypeNumber}),
		"is_storage":         nullable(&genai.Schema{Type: genai.TypeBoolean}),
		"behind_the_meter":   nullable(&genai.Schema{Type: genai.TypeBoolean}),
		"data_center_linked": nullable(&genai.Schema{Type: genai.TypeBoolean}),
	}, "technology", "capacity_mw", "is_storage", "behind_the_meter", "data_center_linked")

	stage := object(map[string]*genai.Schema{
		"value":      nullable(&genai.Schema{Type: genai.TypeString, Enum: []string{"rumor", "announced", "permitting", "interconnection_queue", "interconnection_agreement", "financing", "construction", "operational", "cancelled", "other"}}),
		"confidence": nullable(&genai.Schema{Type: genai.TypeString, Enum: []string{"high", "medium", "low"}}),
		"evidence":   nullable(&genai.Schema{Type: genai.TypeString}),
	}, "value", "confidence", "evidence")

	dates := object(map[string]*genai.Schema{
		"observed_at":    nullable(&genai.Schema{Type: genai.TypeString}),
		"projected_cod":  nullable(&genai.Schema{Type: genai.TypeString}),
		"milestone_date": nullable(&genai.Schema{Type: genai.TypeString}),
	}, "observed_at", "projected_cod", "milestone_date")

	return object(map[string]*genai.Schema{
		"relevant":           {Type: genai.TypeBoolean},
		"reject_reason":      nullable(&genai.Schema{Type: genai.TypeString}),
		"project":            project,
		"location":           location,
		"asset":              asset,
		"stage":              stage,
		"dates":              dates,
		"knowledge_basis":    nullable(&genai.Schema{Type: genai.TypeString}),
		"data_quality_flags": stringArray(),
		"quote":              nullable(&genai.Schema{Type: genai.TypeString}),
	}, "relevant", "reject_reason", "project", "location", "asset", "stage", "dates", "knowledge_basis", "data_quality_flags", "quote")
}
