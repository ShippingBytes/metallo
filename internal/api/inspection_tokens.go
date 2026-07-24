package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/shippingbytes/metallo/internal/auth"
)

// defaultInspectionTokenTTL is the lifetime of a freshly minted inspection
// token when the request does not override it (docs task: "default TTL 1h").
const defaultInspectionTokenTTL = time.Hour

// createInspectionTokenRequest optionally overrides the token TTL (seconds).
type createInspectionTokenRequest struct {
	TTLSeconds int `json:"ttl_seconds"`
}

// createInspectionTokenResponse returns the plaintext token exactly once — it
// is never retrievable again (only its SHA-256 hash is stored).
type createInspectionTokenResponse struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// createInspectionTokenHandler handles POST /api/v1/inspection-tokens
// (admin-only via the chokepoint, since POST is a write method). It generates
// a high-entropy token, stores only its hash, and returns the plaintext once
// for baking into a ramdisk's kernel cmdline (metallo.token=...).
func createInspectionTokenHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}

		ttl := defaultInspectionTokenTTL
		// Body is optional; an empty body keeps the default TTL.
		if r.ContentLength != 0 {
			var req createInspectionTokenRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, "decoding request body: "+err.Error())
				return
			}
			if req.TTLSeconds < 0 {
				writeError(w, http.StatusBadRequest, "ttl_seconds must not be negative")
				return
			}
			if req.TTLSeconds > 0 {
				ttl = time.Duration(req.TTLSeconds) * time.Second
			}
		}

		plaintext, err := newInspectionTokenSecret()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "generating token: "+err.Error())
			return
		}

		principal := "unknown"
		if p, ok := auth.PrincipalFromContext(r.Context()); ok {
			principal = p.Name()
		}

		tok, err := cfg.Store.CreateInspectionToken(r.Context(), plaintext, principal, ttl)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "storing token: "+err.Error())
			return
		}

		// Audit summary: token id + expiry, never the plaintext.
		if detail, err := json.Marshal(map[string]any{
			"token_id":   tok.ID,
			"expires_at": tok.ExpiresAt,
		}); err == nil {
			auth.SetAuditDetail(r.Context(), detail)
		}

		writeJSON(w, http.StatusCreated, createInspectionTokenResponse{
			Token:     plaintext,
			ExpiresAt: tok.ExpiresAt,
		})
	}
}

// newInspectionTokenSecret returns 32 bytes of URL-safe randomness — the
// plaintext inspection token.
func newInspectionTokenSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
