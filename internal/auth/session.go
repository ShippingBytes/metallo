package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"
)

// sessionCookieName is the browser session cookie; oauthStateCookieName holds
// the short-lived PKCE verifier + CSRF state between /login and /callback.
const (
	sessionCookieName    = "prospect_session"
	oauthStateCookieName = "prospect_oauth"
)

// session is the payload sealed into the browser cookie after a successful
// OIDC login. It is authenticated encryption (AES-GCM), so it is both secret
// and tamper-evident — a client cannot forge a role.
type session struct {
	Subject string   `json:"sub"`
	Email   string   `json:"email"`
	Groups  []string `json:"groups,omitempty"`
	Role    Role     `json:"role"`
	Expiry  int64    `json:"exp"` // unix seconds
}

// oauthState is the pre-redirect state sealed with the same codec: the CSRF
// token echoed back by the issuer and the PKCE code_verifier.
type oauthState struct {
	State    string `json:"state"`
	Verifier string `json:"verifier"`
	Expiry   int64  `json:"exp"`
}

// sessionCodec seals/opens cookie payloads with AES-256-GCM. The key is
// derived from the configured secret (or a generated one) via SHA-256 so any
// length of secret yields a valid 32-byte key.
type sessionCodec struct {
	aead cipher.AEAD
}

// newSessionCodec builds a codec from secret. An empty secret triggers a
// generated random key and a loud warning: sessions then do not survive a
// prospectd restart (docs task: "generate+warn if absent").
func newSessionCodec(secret string, logger *slog.Logger) (*sessionCodec, error) {
	var key [32]byte
	if secret == "" {
		if _, err := rand.Read(key[:]); err != nil {
			return nil, fmt.Errorf("generating session key: %w", err)
		}
		if logger != nil {
			logger.Warn("PROSPECT_SESSION_KEY unset: generated an ephemeral session key — all UI sessions are invalidated on restart; set PROSPECT_SESSION_KEY in production")
		}
	} else {
		key = sha256.Sum256([]byte(secret))
	}

	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	return &sessionCodec{aead: aead}, nil
}

// seal marshals v, encrypts it with a fresh nonce, and returns a base64url
// string of nonce||ciphertext.
func (c *sessionCodec) seal(v any) (string, error) {
	plaintext, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshaling session: %w", err)
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("session nonce: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, plaintext, nil)
	return base64URL(sealed), nil
}

// open reverses seal into v. It returns an error on a tampered/expired/garbage
// cookie; callers treat any error as "no valid session".
func (c *sessionCodec) open(s string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return fmt.Errorf("decoding cookie: %w", err)
	}
	ns := c.aead.NonceSize()
	if len(raw) < ns {
		return fmt.Errorf("cookie too short")
	}
	nonce, ciphertext := raw[:ns], raw[ns:]
	plaintext, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return fmt.Errorf("opening cookie: %w", err)
	}
	if err := json.Unmarshal(plaintext, v); err != nil {
		return fmt.Errorf("unmarshaling session: %w", err)
	}
	return nil
}

// decodeSession opens a session cookie and rejects it if expired.
func (c *sessionCodec) decodeSession(cookie string, now time.Time) (session, error) {
	var s session
	if err := c.open(cookie, &s); err != nil {
		return session{}, err
	}
	if now.Unix() >= s.Expiry {
		return session{}, fmt.Errorf("session expired")
	}
	return s, nil
}

func base64URL(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}
