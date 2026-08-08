// Package userid gives every browser a stable anonymous identity so per-user
// state (today: watch lists) works without a login. The id lives in a
// long-lived HttpOnly cookie issued on first contact and is carried through
// the request context to the GraphQL resolvers.
package userid

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"
)

// CookieName is the cookie carrying the anonymous user id.
const CookieName = "candid_uid"

const cookieMaxAge = int(365 * 24 * time.Hour / time.Second)

type contextKey struct{}

// WithID returns ctx carrying id.
func WithID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, contextKey{}, id)
}

// FromContext returns the request's user id, or "" when the request did not
// pass through Middleware.
func FromContext(ctx context.Context) string {
	id, _ := ctx.Value(contextKey{}).(string)
	return id
}

// Middleware attaches the caller's user id to the request context, minting and
// setting one when the request arrives without a usable cookie.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := ""
		if c, err := r.Cookie(CookieName); err == nil {
			id = sanitize(c.Value)
		}
		if id == "" {
			id = newID()
			http.SetCookie(w, &http.Cookie{
				Name:     CookieName,
				Value:    id,
				Path:     "/",
				MaxAge:   cookieMaxAge,
				HttpOnly: true,
				Secure:   isHTTPS(r),
				SameSite: http.SameSiteLaxMode,
			})
		}
		next.ServeHTTP(w, r.WithContext(WithID(r.Context(), id)))
	})
}

// sanitize accepts only ids of the shape we mint, so a hand-edited cookie
// cannot smuggle arbitrary text into the partition key.
func sanitize(v string) string {
	const prefix = "usr_"
	if len(v) != len(prefix)+32 || v[:len(prefix)] != prefix {
		return ""
	}
	if _, err := hex.DecodeString(v[len(prefix):]); err != nil {
		return ""
	}
	return v
}

func newID() string {
	var b [16]byte
	rand.Read(b[:]) // crypto/rand.Read never returns an error as of Go 1.24
	return "usr_" + hex.EncodeToString(b[:])
}

// isHTTPS reports whether the original client request used TLS; API Gateway
// terminates TLS and forwards the scheme in X-Forwarded-Proto.
func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}
