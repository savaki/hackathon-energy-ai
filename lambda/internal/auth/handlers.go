package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
)

// loginState rides in a short-lived cookie between /login and /callback: the
// nonce defends against CSRF on the callback, ReturnTo restores the page the
// user originally asked for.
type loginState struct {
	Nonce    string `json:"nonce"`
	ReturnTo string `json:"return_to"`
}

// LoginHandler redirects the browser to Auth0's hosted login page.
func (s *Service) LoginHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg, err := s.config(r.Context())
		if err != nil {
			serverError(w, "load auth config", err)
			return
		}

		state := loginState{
			Nonce:    randomToken(),
			ReturnTo: sanitizeReturnTo(r.URL.Query().Get("return_to")),
		}
		encoded, _ := json.Marshal(state)
		http.SetCookie(w, &http.Cookie{
			Name:     stateCookie,
			Value:    base64.RawURLEncoding.EncodeToString(encoded),
			Path:     "/",
			MaxAge:   300,
			HttpOnly: true,
			Secure:   s.secureCookies(),
			SameSite: http.SameSiteLaxMode,
		})

		q := url.Values{
			"response_type": {"code"},
			"client_id":     {cfg.ClientID},
			"redirect_uri":  {s.baseURL + "/callback"},
			"scope":         {"openid profile email"},
			"state":         {state.Nonce},
		}
		http.Redirect(w, r, "https://"+cfg.Domain+"/authorize?"+q.Encode(), http.StatusFound)
	}
}

// CallbackHandler exchanges the authorization code for tokens
// (server-to-server, authenticated with the client secret) and mints the
// session cookie.
func (s *Service) CallbackHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg, err := s.config(r.Context())
		if err != nil {
			serverError(w, "load auth config", err)
			return
		}

		state, ok := readLoginState(r)
		clearCookie(w, stateCookie, s.secureCookies())
		if !ok || r.URL.Query().Get("state") != state.Nonce {
			http.Error(w, "login session expired or state mismatch; retry /login", http.StatusBadRequest)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "missing authorization code", http.StatusBadRequest)
			return
		}

		claims, err := s.exchangeCode(r.Context(), cfg, code)
		if err != nil {
			serverError(w, "exchange authorization code", err)
			return
		}

		http.SetCookie(w, &http.Cookie{
			Name: SessionCookie,
			Value: mintSession([]byte(cfg.SessionSecret), Session{
				Sub:   claims.Sub,
				Email: claims.Email,
				Exp:   s.now().Add(sessionTTL).Unix(),
			}),
			Path:     "/",
			MaxAge:   int(sessionTTL.Seconds()),
			HttpOnly: true,
			Secure:   s.secureCookies(),
			SameSite: http.SameSiteLaxMode,
		})
		http.Redirect(w, r, state.ReturnTo, http.StatusFound)
	}
}

// LogoutHandler clears the session cookie and ends the Auth0-side session.
func (s *Service) LogoutHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		clearCookie(w, SessionCookie, s.secureCookies())

		cfg, err := s.config(r.Context())
		if err != nil {
			// Local session is gone regardless; don't fail the logout.
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		q := url.Values{
			"client_id": {cfg.ClientID},
			"returnTo":  {s.baseURL + "/"},
		}
		http.Redirect(w, r, "https://"+cfg.Domain+"/v2/logout?"+q.Encode(), http.StatusFound)
	}
}

type userInfo struct {
	Sub   string `json:"sub"`
	Email string `json:"email"`
}

func (s *Service) exchangeCode(ctx context.Context, cfg Config, code string) (userInfo, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {cfg.ClientID},
		"client_secret": {cfg.ClientSecret},
		"code":          {code},
		"redirect_uri":  {s.baseURL + "/callback"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+cfg.Domain+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return userInfo{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := s.client.Do(req)
	if err != nil {
		return userInfo{}, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return userInfo{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return userInfo{}, fmt.Errorf("token endpoint returned %d: %s", resp.StatusCode, body)
	}

	var tr struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return userInfo{}, fmt.Errorf("parse token response: %w", err)
	}
	if tr.AccessToken == "" {
		return userInfo{}, fmt.Errorf("token response has no access_token")
	}

	// Treat the access token as opaque and let Auth0 validate it at /userinfo.
	// This avoids trusting claims from an ID token that has only been decoded
	// rather than cryptographically verified.
	infoReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+cfg.Domain+"/userinfo", nil)
	if err != nil {
		return userInfo{}, err
	}
	infoReq.Header.Set("Authorization", "Bearer "+tr.AccessToken)
	infoResp, err := s.client.Do(infoReq)
	if err != nil {
		return userInfo{}, err
	}
	defer infoResp.Body.Close()

	infoBody, err := io.ReadAll(io.LimitReader(infoResp.Body, 1<<20))
	if err != nil {
		return userInfo{}, err
	}
	if infoResp.StatusCode != http.StatusOK {
		return userInfo{}, fmt.Errorf("userinfo endpoint returned %d: %s", infoResp.StatusCode, infoBody)
	}

	var claims userInfo
	if err := json.Unmarshal(infoBody, &claims); err != nil {
		return userInfo{}, fmt.Errorf("parse userinfo response: %w", err)
	}
	if claims.Sub == "" {
		return userInfo{}, fmt.Errorf("userinfo response has no sub claim")
	}
	return claims, nil
}

func readLoginState(r *http.Request) (loginState, bool) {
	c, err := r.Cookie(stateCookie)
	if err != nil {
		return loginState{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return loginState{}, false
	}
	var state loginState
	if err := json.Unmarshal(raw, &state); err != nil || state.Nonce == "" {
		return loginState{}, false
	}
	if state.ReturnTo == "" {
		state.ReturnTo = "/"
	}
	return state, true
}

// sanitizeReturnTo only accepts same-site absolute paths, so the login flow
// can't be used as an open redirect.
func sanitizeReturnTo(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return "/"
	}
	return p
}

func clearCookie(w http.ResponseWriter, name string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func serverError(w http.ResponseWriter, what string, err error) {
	log.Printf("auth: %s: %v", what, err)
	http.Error(w, "authentication is unavailable", http.StatusInternalServerError)
}
