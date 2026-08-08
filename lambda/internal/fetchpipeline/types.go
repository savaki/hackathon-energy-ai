package fetchpipeline

import "time"

const (
	Source             = "puct"
	Dataset            = "daily_filing"
	RegisteredSource   = "puct.daily"
	PromptVersion      = "puct_daily_v1"
	EvaluationProvider = "openai"
)

// DailyFiling mirrors one row from the PUCT daily filings table.
type DailyFiling struct {
	ControlNumber     string `json:"control_number"`
	ItemNumber        string `json:"item_number"`
	ItemType          string `json:"item_type,omitempty"`
	DateFiled         string `json:"date_filed,omitempty"`
	UtilityType       string `json:"utility_type,omitempty"`
	FilingParty       string `json:"filing_party,omitempty"`
	FilingDescription string `json:"filing_description,omitempty"`
	DocumentsURL      string `json:"documents_url,omitempty"`
}

// RawRecord is the exact source-only record persisted to S3 before evaluation.
type RawRecord struct {
	RecordID      string      `json:"record_id"`
	Source        string      `json:"source"`
	Dataset       string      `json:"dataset"`
	SourceURL     string      `json:"source_url"`
	ArtifactKey   string      `json:"artifact_key"`
	FetchedAt     time.Time   `json:"fetched_at"`
	ObservedAt    time.Time   `json:"observed_at"`
	ContentHash   string      `json:"content_hash"`
	SchemaVersion int         `json:"schema_version"`
	Payload       DailyFiling `json:"payload"`
}

type Project struct {
	CanonicalName    *string  `json:"canonical_name" dynamodbav:"canonical_name"`
	Aliases          []string `json:"aliases" dynamodbav:"aliases"`
	Developer        *string  `json:"developer" dynamodbav:"developer"`
	Counterparty     *string  `json:"counterparty" dynamodbav:"counterparty"`
	CounterpartyRole *string  `json:"counterparty_role" dynamodbav:"counterparty_role"`
	AmendmentOrdinal *int     `json:"amendment_ordinal" dynamodbav:"amendment_ordinal"`
	Phase            *string  `json:"phase" dynamodbav:"phase"`
}

type Location struct {
	State         *string  `json:"state" dynamodbav:"state"`
	County        *string  `json:"county" dynamodbav:"county"`
	City          *string  `json:"city" dynamodbav:"city"`
	Latitude      *float64 `json:"latitude" dynamodbav:"latitude"`
	Longitude     *float64 `json:"longitude" dynamodbav:"longitude"`
	POISubstation *string  `json:"poi_substation" dynamodbav:"poi_substation"`
}

type Asset struct {
	Technology       *string  `json:"technology" dynamodbav:"technology"`
	CapacityMW       *float64 `json:"capacity_mw" dynamodbav:"capacity_mw"`
	IsStorage        *bool    `json:"is_storage" dynamodbav:"is_storage"`
	BehindTheMeter   *bool    `json:"behind_the_meter" dynamodbav:"behind_the_meter"`
	DataCenterLinked *bool    `json:"data_center_linked" dynamodbav:"data_center_linked"`
}

type Stage struct {
	Value      *string `json:"value" dynamodbav:"value"`
	Confidence *string `json:"confidence" dynamodbav:"confidence"`
	Evidence   *string `json:"evidence" dynamodbav:"evidence"`
}

type Dates struct {
	ObservedAt    *string `json:"observed_at" dynamodbav:"observed_at"`
	ProjectedCOD  *string `json:"projected_cod" dynamodbav:"projected_cod"`
	MilestoneDate *string `json:"milestone_date" dynamodbav:"milestone_date"`
}

type Provenance struct {
	Source    string  `json:"source" dynamodbav:"source"`
	Dataset   string  `json:"dataset" dynamodbav:"dataset"`
	RecordID  string  `json:"record_id" dynamodbav:"record_id"`
	SourceURL string  `json:"source_url" dynamodbav:"source_url"`
	Quote     *string `json:"quote" dynamodbav:"quote"`
}

// Evaluation is the schema-constrained value returned by the OpenAI-backed ADK agent.
type Evaluation struct {
	Relevant         bool     `json:"relevant"`
	RejectReason     *string  `json:"reject_reason"`
	Project          Project  `json:"project"`
	Location         Location `json:"location"`
	Asset            Asset    `json:"asset"`
	Stage            Stage    `json:"stage"`
	Dates            Dates    `json:"dates"`
	KnowledgeBasis   *string  `json:"knowledge_basis"`
	DataQualityFlags []string `json:"data_quality_flags"`
	Quote            *string  `json:"quote"`
}

// Signal is the OpenAI-evaluated record stored in {env}-{repo}--projects.
type Signal struct {
	PK                      string     `json:"-" dynamodbav:"pk"`
	SK                      string     `json:"-" dynamodbav:"sk"`
	RecordID                string     `json:"record_id" dynamodbav:"record_id"`
	Source                  string     `json:"source" dynamodbav:"source"`
	Dataset                 string     `json:"dataset" dynamodbav:"dataset"`
	RawRecordS3Key          string     `json:"raw_record_s3_key" dynamodbav:"raw_record_s3_key"`
	EvaluationProvider      string     `json:"evaluation_provider" dynamodbav:"evaluation_provider"`
	EvaluationModel         string     `json:"evaluation_model" dynamodbav:"evaluation_model"`
	EvaluationPromptVersion string     `json:"evaluation_prompt_version" dynamodbav:"evaluation_prompt_version"`
	EvaluatedAt             time.Time  `json:"evaluated_at" dynamodbav:"evaluated_at"`
	Relevant                bool       `json:"relevant" dynamodbav:"relevant"`
	RejectReason            *string    `json:"reject_reason" dynamodbav:"reject_reason"`
	Project                 Project    `json:"project" dynamodbav:"project"`
	Location                Location   `json:"location" dynamodbav:"location"`
	Asset                   Asset      `json:"asset" dynamodbav:"asset"`
	Stage                   Stage      `json:"stage" dynamodbav:"stage"`
	Dates                   Dates      `json:"dates" dynamodbav:"dates"`
	KnowledgeBasis          *string    `json:"knowledge_basis" dynamodbav:"knowledge_basis"`
	DataQualityFlags        []string   `json:"data_quality_flags" dynamodbav:"data_quality_flags"`
	Provenance              Provenance `json:"provenance" dynamodbav:"provenance"`
}

func NewSignal(record RawRecord, rawRecordKey, model string, evaluatedAt time.Time, e Evaluation) Signal {
	return Signal{
		PK:                      "SIGNAL#puct#" + record.RecordID,
		SK:                      "SIGNAL",
		RecordID:                record.RecordID,
		Source:                  record.Source,
		Dataset:                 record.Dataset,
		RawRecordS3Key:          rawRecordKey,
		EvaluationProvider:      EvaluationProvider,
		EvaluationModel:         model,
		EvaluationPromptVersion: PromptVersion,
		EvaluatedAt:             evaluatedAt.UTC(),
		Relevant:                e.Relevant,
		RejectReason:            e.RejectReason,
		Project:                 e.Project,
		Location:                e.Location,
		Asset:                   e.Asset,
		Stage:                   e.Stage,
		Dates:                   e.Dates,
		KnowledgeBasis:          e.KnowledgeBasis,
		DataQualityFlags:        e.DataQualityFlags,
		Provenance: Provenance{
			Source: record.Source, Dataset: record.Dataset, RecordID: record.RecordID,
			SourceURL: record.SourceURL, Quote: e.Quote,
		},
	}
}

type RunRequest struct {
	From       time.Time
	To         time.Time
	JobKey     string
	JobVersion int64
}

type RunResult struct {
	RawObjectCount int
	RecordCount    int
	SignalCount    int
	RejectedCount  int
}
