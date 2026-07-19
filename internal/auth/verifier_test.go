package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// jwksIssuer is a minimal OIDC issuer fake: it serves a discovery document and
// a JWKS built from a freshly generated RSA key, and can sign id_tokens. It
// exists so the JWT verification path is tested with real crypto but without
// dex or any network — go test needs nothing external.
type jwksIssuer struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	kid    string
}

func newJWKSIssuer(t *testing.T) *jwksIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	ji := &jwksIssuer{key: key, kid: "test-key-1"}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		iss := ji.server.URL
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                iss,
			"authorization_endpoint":                iss + "/auth",
			"token_endpoint":                        iss + "/token",
			"jwks_uri":                              iss + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		set := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
			Key:       key.Public(),
			KeyID:     ji.kid,
			Algorithm: string(jose.RS256),
			Use:       "sig",
		}}}
		_ = json.NewEncoder(w).Encode(set)
	})
	ji.server = httptest.NewServer(mux)
	t.Cleanup(ji.server.Close)
	return ji
}

// sign builds and signs an id_token with the given claims.
func (ji *jwksIssuer) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: ji.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", ji.kid),
	)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	obj, err := signer.Sign(payload)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	tok, err := obj.CompactSerialize()
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	return tok
}

func TestOIDCVerifierVerifiesRealJWT(t *testing.T) {
	ji := newJWKSIssuer(t)
	ctx := context.Background()

	prov, err := newOIDCProvider(ctx, Config{Issuer: ji.server.URL, ClientID: "prospect-ui"})
	if err != nil {
		t.Fatalf("newOIDCProvider: %v", err)
	}

	raw := ji.sign(t, map[string]any{
		"iss":    ji.server.URL,
		"aud":    "prospect-ui",
		"sub":    "user-123",
		"email":  "admin@prospect.lab",
		"groups": []string{"prospect-admins"},
		"exp":    time.Now().Add(time.Hour).Unix(),
		"iat":    time.Now().Unix(),
	})

	claims, err := prov.verifier.Verify(ctx, raw)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if claims.Subject != "user-123" || claims.Email != "admin@prospect.lab" {
		t.Fatalf("claims = %+v, unexpected", claims)
	}
	if len(claims.Groups) != 1 || claims.Groups[0] != "prospect-admins" {
		t.Fatalf("groups = %v, want [prospect-admins]", claims.Groups)
	}
}

func TestOIDCVerifierRejectsWrongAudienceAndExpiry(t *testing.T) {
	ji := newJWKSIssuer(t)
	ctx := context.Background()
	prov, err := newOIDCProvider(ctx, Config{Issuer: ji.server.URL, ClientID: "prospect-ui"})
	if err != nil {
		t.Fatalf("newOIDCProvider: %v", err)
	}

	// Wrong audience.
	wrongAud := ji.sign(t, map[string]any{
		"iss": ji.server.URL, "aud": "someone-else", "sub": "u", "exp": time.Now().Add(time.Hour).Unix(),
	})
	if _, err := prov.verifier.Verify(ctx, wrongAud); err == nil {
		t.Fatal("expected wrong-audience token to be rejected")
	}

	// Expired.
	expired := ji.sign(t, map[string]any{
		"iss": ji.server.URL, "aud": "prospect-ui", "sub": "u", "exp": time.Now().Add(-time.Hour).Unix(),
	})
	if _, err := prov.verifier.Verify(ctx, expired); err == nil {
		t.Fatal("expected expired token to be rejected")
	}
}
