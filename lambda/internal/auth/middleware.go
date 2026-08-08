package auth

import (
	"context"
	"net/http"
	"net/url"
)

// User is the authenticated identity handlers can read from the request
// context.
type User struct {
	Sub   string
	Email string
}

type userKey struct{}

// UserFrom returns the authenticated user, if any.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userKey{}).(User)
	return u, ok
}

var stubUser = User{Sub: "local-dev", Email: "dev@localhost"}

// Protect requires a valid session cookie. Requests without one are sent to
// /login (pages) or given 401 JSON (the GraphQL API). When the service is
// disabled, every request proceeds as a stub user.
func (s *Service) Protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Disabled {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, stubUser)))
			return
		}

		cfg, err := s.config(r.Context())
		if err != nil {
			serverError(w, "load auth config", err)
			return
		}

		if c, err := r.Cookie(SessionCookie); err == nil {
			if sess, ok := verifySession([]byte(cfg.SessionSecret), c.Value, s.now()); ok {
				user := User{Sub: sess.Sub, Email: sess.Email}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
				return
			}
		}

		if isAPIRequest(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		http.Redirect(w, r, "/login?return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
	})
}

// isAPIRequest separates fetch-style calls (which need a 401 they can react
// to) from page navigations (which should bounce through the login redirect).
func isAPIRequest(r *http.Request) bool {
	return r.URL.Path == "/graphql" || r.Header.Get("Sec-Fetch-Mode") == "cors"
}
