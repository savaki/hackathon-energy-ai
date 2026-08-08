package secretconfig

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

type fakeSecrets struct{ value string }

func (f fakeSecrets) GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	return &secretsmanager.GetSecretValueOutput{SecretString: &f.value}, nil
}

func TestOpenAIKey(t *testing.T) {
	got, err := OpenAIKey(context.Background(), fakeSecrets{value: `{"openai_api_key":"sk-test"}`}, "dev/hackathon-energy-ai")
	if err != nil {
		t.Fatalf("OpenAIKey: %v", err)
	}
	if got != "sk-test" {
		t.Fatalf("key = %q", got)
	}
}
