// Package auth implements the server-side Auth0 login flow: it loads the
// tenant configuration from Secrets Manager, exchanges authorization codes
// for tokens, and maintains the browser session with an HMAC-signed cookie.
//
// Set AUTH_DISABLED=true to bypass Auth0 entirely (local development);
// every request then runs as a stub user and no secret is fetched.
package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

const (
	// SessionCookie holds the signed session token.
	SessionCookie = "session"
	stateCookie   = "auth_state"
)

// Config is the JSON shape of the {env}/hackathon-energy-ai secret.
type Config struct {
	Domain        string `json:"auth0_domain"`
	ClientID      string `json:"auth0_client_id"`
	ClientSecret  string `json:"auth0_client_secret"`
	SessionSecret string `json:"session_secret"`
}

// Service issues login redirects, handles the OAuth callback, and verifies
// session cookies. The Auth0 configuration is fetched once per process and
// cached for its lifetime.
type Service struct {
	// Disabled bypasses all checks; requests run as a stub user.
	Disabled bool

	baseURL string
	loadCfg func(context.Context) (Config, error)
	client  *http.Client
	now     func() time.Time

	once    sync.Once
	cfg     Config
	loadErr error
}

// New builds a Service from the environment: AUTH_DISABLED, BASE_URL, and
// (via Secrets Manager on first use) SECRET_NAME.
func New() *Service {
	return &Service{
		Disabled: os.Getenv("AUTH_DISABLED") == "true",
		baseURL:  strings.TrimSuffix(os.Getenv("BASE_URL"), "/"),
		loadCfg:  loadFromSecretsManager,
		client:   &http.Client{Timeout: 10 * time.Second},
		now:      time.Now,
	}
}

func (s *Service) config(ctx context.Context) (Config, error) {
	s.once.Do(func() { s.cfg, s.loadErr = s.loadCfg(ctx) })
	return s.cfg, s.loadErr
}

// secureCookies reports whether cookies should be marked Secure; plain-http
// local runs (BASE_URL=http://localhost:…) must not set it or browsers drop
// the cookie.
func (s *Service) secureCookies() bool {
	return strings.HasPrefix(s.baseURL, "https://")
}

func loadFromSecretsManager(ctx context.Context) (Config, error) {
	name := os.Getenv("SECRET_NAME")
	if name == "" {
		return Config{}, errors.New("SECRET_NAME is not set (or set AUTH_DISABLED=true)")
	}

	awsCfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return Config{}, fmt.Errorf("load aws config: %w", err)
	}

	out, err := secretsmanager.NewFromConfig(awsCfg).GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: &name,
	})
	if err != nil {
		return Config{}, fmt.Errorf("get secret %s: %w", name, err)
	}

	if out.SecretString == nil {
		return Config{}, fmt.Errorf("secret %s does not contain a string value", name)
	}

	var c Config
	if err := json.Unmarshal([]byte(*out.SecretString), &c); err != nil {
		return Config{}, fmt.Errorf("parse secret %s: %w", name, err)
	}
	for k, v := range map[string]string{
		"auth0_domain":        c.Domain,
		"auth0_client_id":     c.ClientID,
		"auth0_client_secret": c.ClientSecret,
		"session_secret":      c.SessionSecret,
	} {
		if v == "" {
			return Config{}, fmt.Errorf("secret %s is missing key %s", name, k)
		}
	}
	return c, nil
}

func randomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand failure is unrecoverable
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
