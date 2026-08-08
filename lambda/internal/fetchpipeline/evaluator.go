package fetchpipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

const evaluatorInstruction = `Evaluate one Texas PUCT daily filing as an energy-project origination signal.

Use only the supplied raw record. Do not invent missing facts.
- relevant is true only when the filing identifies a concrete generation, storage, transmission, gas-pipeline, data-center, or large industrial-load project.
- executed generation interconnection agreements map to stage.value interconnection_agreement.
- preserve uncertainty with null fields and low/medium confidence.
- quote must be an exact supporting excerpt from payload.filing_description.
- observed_at and milestone_date use YYYY-MM-DD.
- if irrelevant, set relevant false, explain reject_reason, and leave unsupported project fields null.
- data_quality_flags is always an array.
`

type Evaluator struct {
	runner *runner.Runner
	seq    atomic.Uint64
}

func NewEvaluator(m *OpenAIModel) (*Evaluator, error) {
	if m == nil {
		return nil, errors.New("evaluator requires a model")
	}
	a, err := llmagent.New(llmagent.Config{
		Name:        "puct_signal_evaluator",
		Description: "Evaluates one raw PUCT filing into a canonical project signal.",
		Model:       m,
		Mode:        llmagent.ModeChat,
		InstructionProvider: func(agent.ReadonlyContext) (string, error) {
			return evaluatorInstruction, nil
		},
		OutputSchema: EvaluationSchema(),
		GenerateContentConfig: &genai.GenerateContentConfig{
			MaxOutputTokens: 4096,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create ADK evaluator agent: %w", err)
	}
	r, err := runner.New(runner.Config{
		AppName:           "energy_fetch_pipeline",
		Agent:             a,
		SessionService:    session.InMemoryService(),
		AutoCreateSession: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create ADK runner: %w", err)
	}
	return &Evaluator{runner: r}, nil
}

func (e *Evaluator) Evaluate(ctx context.Context, record RawRecord) (Evaluation, error) {
	raw, err := json.Marshal(record)
	if err != nil {
		return Evaluation{}, fmt.Errorf("encode raw record: %w", err)
	}
	sessionID := fmt.Sprintf("%s-%d", record.RecordID, e.seq.Add(1))
	msg := genai.NewContentFromText(string(raw), genai.RoleUser)

	var output strings.Builder
	for event, runErr := range e.runner.Run(ctx, "fetch_worker", sessionID, msg, agent.RunConfig{}) {
		if runErr != nil {
			return Evaluation{}, fmt.Errorf("run ADK evaluator: %w", runErr)
		}
		if event == nil || !event.IsFinalResponse() || event.Content == nil {
			continue
		}
		for _, part := range event.Content.Parts {
			if part != nil && part.Text != "" && !part.Thought {
				output.WriteString(part.Text)
			}
		}
	}
	if output.Len() == 0 {
		return Evaluation{}, errors.New("ADK evaluator returned no final output")
	}

	var evaluated Evaluation
	if err := json.Unmarshal([]byte(output.String()), &evaluated); err != nil {
		return Evaluation{}, fmt.Errorf("decode ADK evaluator output: %w", err)
	}
	if evaluated.DataQualityFlags == nil {
		evaluated.DataQualityFlags = []string{}
	}
	if evaluated.Relevant && evaluated.Project.CanonicalName == nil {
		return Evaluation{}, errors.New("ADK evaluator marked record relevant without project.canonical_name")
	}
	if !evaluated.Relevant && evaluated.RejectReason == nil {
		return Evaluation{}, errors.New("ADK evaluator marked record irrelevant without reject_reason")
	}
	return evaluated, nil
}
