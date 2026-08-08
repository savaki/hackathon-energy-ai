package fetchpipeline

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openai/openai-go/v3/responses"
)

func TestEvaluatorUsesADKHarnessAndStrictOpenAISchema(t *testing.T) {
	var captured responses.ResponseNewParams
	m := &OpenAIModel{
		name: "test-model",
		create: func(_ context.Context, params responses.ResponseNewParams) (string, map[string]any, error) {
			captured = params
			return `{
				"relevant":true,
				"reject_reason":null,
				"project":{"canonical_name":"Example Solar","aliases":[],"developer":"Example Energy LLC","counterparty":null,"counterparty_role":null,"amendment_ordinal":null,"phase":null},
				"location":{"state":"TX","county":null,"city":null,"latitude":null,"longitude":null,"poi_substation":null},
				"asset":{"technology":"solar_pv","capacity_mw":null,"is_storage":false,"behind_the_meter":null,"data_center_linked":null},
				"stage":{"value":"interconnection_agreement","confidence":"high","evidence":"Standard Generation Interconnection Agreement"},
				"dates":{"observed_at":"2026-08-08","projected_cod":null,"milestone_date":"2026-08-08"},
				"knowledge_basis":null,
				"data_quality_flags":[],
				"quote":"Standard Generation Interconnection Agreement"
			}`, map[string]any{"response_id": "resp_test"}, nil
		},
	}
	evaluator, err := NewEvaluator(m)
	if err != nil {
		t.Fatalf("NewEvaluator: %v", err)
	}
	record := RawRecord{
		RecordID: "abc", Source: Source, Dataset: Dataset,
		SourceURL: "https://example.test/doc", FetchedAt: time.Now(), ObservedAt: time.Now(),
		Payload: DailyFiling{FilingDescription: "Standard Generation Interconnection Agreement"},
	}
	got, err := evaluator.Evaluate(context.Background(), record)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if !got.Relevant || got.Project.CanonicalName == nil || *got.Project.CanonicalName != "Example Solar" {
		t.Fatalf("evaluation = %#v", got)
	}
	if captured.Text.Format.OfJSONSchema == nil {
		t.Fatal("OpenAI request did not contain a JSON schema")
	}
	wire, err := json.Marshal(captured)
	if err != nil {
		t.Fatalf("marshal captured request: %v", err)
	}
	for _, want := range []string{`"strict":true`, `"additionalProperties":false`, `"store":false`} {
		if !strings.Contains(string(wire), want) {
			t.Fatalf("request missing %s: %s", want, wire)
		}
	}
	if captured.Instructions.Value == "" {
		t.Fatal("ADK instruction was not forwarded to OpenAI")
	}
}
