package tceq

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// DefaultTokenURL issues an anonymous bearer token for the Permit Search API.
// No credentials are involved: the endpoint hands one to anybody who asks with
// the right appName.
const DefaultTokenURL = "https://permit-search.tceq.texas.gov/psp-webservices/v1/token?appName=psp-frontend"

// AppName is the value of the mandatory AppName header. Omitting the header
// returns HTTP 400 with body:
//
//	Required header 'AppName' is not present.
//
// It is not interchangeable with the appName query parameter on the token
// endpoint — both are required, in their respective places.
const AppName = "psp-frontend"

// DefaultTokenRefreshBefore is how long before expiry a cached token is
// proactively replaced. Five minutes is comfortably longer than any single
// paginated run's remaining work but short enough not to churn tokens.
const DefaultTokenRefreshBefore = 5 * time.Minute

// DefaultAssumedTokenTTL is the lifetime assumed when a token's exp claim
// cannot be read.
//
// It is deliberately far shorter than the 24 hours actually observed: an
// undecodable token is a signal that the issuer changed, and the safe reaction
// to "I do not know when this expires" is to re-fetch often, never to treat it
// as permanent.
const DefaultAssumedTokenTTL = time.Hour

// ErrToken is wrapped by every token acquisition failure.
var ErrToken = errors.New("tceq: token")

// TokenConfig configures a [TokenSource]. The zero value is usable.
type TokenConfig struct {
	// URL overrides [DefaultTokenURL].
	URL string
	// RefreshBefore is the pre-expiry refresh margin. Zero means
	// [DefaultTokenRefreshBefore].
	RefreshBefore time.Duration
	// AssumedTTL is the lifetime used when the exp claim is unreadable. Zero
	// means [DefaultAssumedTokenTTL].
	AssumedTTL time.Duration
}

// TokenSource acquires and caches an anonymous bearer token for the Permit
// Search API. It is safe for concurrent use; concurrent callers that arrive
// while a token is being fetched wait for that fetch rather than starting their
// own.
//
// The response is a bare JWT served as text/plain — not JSON, despite the
// endpoint's shape. Its exp claim was 24 hours out when verified live on
// 2026-08-06, which contradicts docs/SOURCES.md calling the token
// "short-lived". The claim is read rather than trusted from documentation, and
// an unreadable claim falls back to [TokenConfig.AssumedTTL].
type TokenSource struct {
	cfg   TokenConfig
	http  core.HTTPClient
	clock core.Clock

	mu      sync.Mutex
	token   string
	expires time.Time
}

// NewTokenSource returns a token source backed by the polite HTTP client. The
// clock is used for every expiry decision so that tests need not sleep.
func NewTokenSource(httpClient core.HTTPClient, clock core.Clock, cfg TokenConfig) *TokenSource {
	if cfg.URL == "" {
		cfg.URL = DefaultTokenURL
	}
	if cfg.RefreshBefore <= 0 {
		cfg.RefreshBefore = DefaultTokenRefreshBefore
	}
	if cfg.AssumedTTL <= 0 {
		cfg.AssumedTTL = DefaultAssumedTokenTTL
	}
	return &TokenSource{cfg: cfg, http: httpClient, clock: clock}
}

// Get returns a valid token, fetching one if the cache is empty or the cached
// token is within [TokenConfig.RefreshBefore] of expiry.
func (t *TokenSource) Get(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token != "" && t.clock != nil && t.clock.Now().Add(t.cfg.RefreshBefore).Before(t.expires) {
		return t.token, nil
	}
	return t.fetchLocked(ctx)
}

// Invalidate discards the cached token so the next [TokenSource.Get] fetches a
// fresh one. Call it when the API rejects a request with 401 or 403: the token
// may have been revoked before its stated expiry, and the stated expiry is the
// only thing the cache knows.
func (t *TokenSource) Invalidate() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.token = ""
	t.expires = time.Time{}
}

// fetchLocked retrieves a new token. t.mu must be held.
func (t *TokenSource) fetchLocked(ctx context.Context) (string, error) {
	if t.http == nil {
		return "", fmt.Errorf("%w: nil HTTP client", ErrToken)
	}
	if t.clock == nil {
		return "", fmt.Errorf("%w: nil clock", ErrToken)
	}
	resp, err := t.http.Do(ctx, core.Request{Method: "GET", URL: t.cfg.URL})
	if err != nil {
		return "", fmt.Errorf("%w: fetch: %w", ErrToken, err)
	}
	tok, err := parseToken(resp.Body)
	if err != nil {
		return "", err
	}
	issued := resp.FetchedAt
	if issued.IsZero() {
		issued = t.clock.Now()
	}
	exp, ok := tokenExpiry(tok)
	if !ok {
		exp = issued.Add(t.cfg.AssumedTTL)
	}
	t.token, t.expires = tok, exp
	return tok, nil
}

// Expiry returns the cached token's expiry and whether a token is cached. It
// exists so a caller can log how long a run has left without forcing a fetch.
func (t *TokenSource) Expiry() (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.expires, t.token != ""
}

// parseToken extracts the token from a response body.
//
// The primary and verified form is a bare JWT as text/plain. A JSON object
// carrying the token under one of the conventional keys is accepted as a
// fallback, so that the endpoint growing a wrapper does not break the crawler —
// but a JSON body with no recognisable token field is an error, not an empty
// token, because an empty Authorization header fails with an opaque 403.
func parseToken(body []byte) (string, error) {
	s := strings.TrimSpace(string(body))
	if s == "" {
		return "", fmt.Errorf("%w: empty response body", ErrToken)
	}
	if s[0] == '{' {
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			return "", fmt.Errorf("%w: body looks like JSON but does not parse: %w", ErrToken, err)
		}
		for _, k := range []string{"token", "access_token", "accessToken", "jwt", "id_token"} {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v), nil
			}
		}
		return "", fmt.Errorf("%w: JSON body carries no token field", ErrToken)
	}
	if strings.ContainsAny(s, " \t\r\n") {
		return "", fmt.Errorf("%w: response is not a bare token (contains whitespace): %s", ErrToken, snippet(s))
	}
	return s, nil
}

// tokenExpiry reads the exp claim from a JWT payload without verifying the
// signature.
//
// Not verifying is correct here and worth stating: this is an anonymous token
// we were just handed by the issuer over TLS, and we are the audience. The only
// thing being extracted is a scheduling hint about when to ask for another one.
// A forged exp would cost an extra token fetch, nothing more.
func tokenExpiry(tok string) (time.Time, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0).UTC(), true
}
