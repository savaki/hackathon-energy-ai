package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"time"
)

const sessionTTL = 12 * time.Hour

// Session identifies a logged-in user. It travels as
// base64url(json).base64url(hmac-sha256) in the session cookie — stateless,
// so verification needs no store and no Auth0 round-trip.
type Session struct {
	Sub   string `json:"sub"`
	Email string `json:"email"`
	Exp   int64  `json:"exp"`
}

func mintSession(secret []byte, s Session) string {
	payload, err := json.Marshal(s)
	if err != nil {
		panic(err) // marshaling a plain struct cannot fail
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + sign(secret, encoded)
}

func verifySession(secret []byte, token string, now time.Time) (Session, bool) {
	encoded, sig, ok := splitToken(token)
	if !ok || !hmac.Equal([]byte(sign(secret, encoded)), []byte(sig)) {
		return Session{}, false
	}

	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Session{}, false
	}
	var s Session
	if err := json.Unmarshal(payload, &s); err != nil {
		return Session{}, false
	}
	if s.Sub == "" || now.Unix() >= s.Exp {
		return Session{}, false
	}
	return s, true
}

func sign(secret []byte, payload string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func splitToken(token string) (payload, sig string, ok bool) {
	for i := len(token) - 1; i >= 0; i-- {
		if token[i] == '.' {
			return token[:i], token[i+1:], true
		}
	}
	return "", "", false
}
