package secretconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

type secretsClient interface {
	GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// OpenAIKey loads openai_api_key from the shared {env}/hackathon-energy-ai secret.
func OpenAIKey(ctx context.Context, client secretsClient, secretName string) (string, error) {
	if client == nil || strings.TrimSpace(secretName) == "" {
		return "", errors.New("Secrets Manager client and SECRET_NAME are required")
	}
	out, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: &secretName})
	if err != nil {
		return "", fmt.Errorf("get secret %s: %w", secretName, err)
	}
	if out.SecretString == nil {
		return "", fmt.Errorf("secret %s does not contain a string value", secretName)
	}
	var value struct {
		OpenAIAPIKey string `json:"openai_api_key"`
	}
	if err := json.Unmarshal([]byte(*out.SecretString), &value); err != nil {
		return "", fmt.Errorf("parse secret %s: %w", secretName, err)
	}
	if strings.TrimSpace(value.OpenAIAPIKey) == "" {
		return "", fmt.Errorf("secret %s is missing key openai_api_key", secretName)
	}
	return value.OpenAIAPIKey, nil
}
