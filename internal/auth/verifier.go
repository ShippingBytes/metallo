package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Claims is the subset of id_token claims Prospect uses: a stable subject, the
// email (shown in audit + used for lab email→role mapping), and groups (the
// primary RBAC input).
type Claims struct {
	Subject string
	Email   string
	Groups  []string
}

// TokenVerifier verifies a raw id_token (bearer or session-exchanged) and
// returns its claims. The production implementation checks the issuer's JWKS
// signature, audience, and expiry via coreos/go-oidc; tests substitute a fake
// or a real verifier pointed at an httptest issuer.
type TokenVerifier interface {
	Verify(ctx context.Context, rawIDToken string) (*Claims, error)
}

// oauthFlow is the browser authorization-code + PKCE surface the flow handlers
// need, abstracted so tests can drive Login/Callback without a live issuer.
type oauthFlow interface {
	authCodeURL(state, challenge string) string
	exchange(ctx context.Context, code, verifier string) (rawIDToken string, err error)
}

// oidcProvider bundles the two things New extracts from an OIDC discovery
// document: a verifier and a browser flow.
type oidcProvider struct {
	verifier TokenVerifier
	flow     oauthFlow
}

// oidcVerifier adapts *oidc.IDTokenVerifier to TokenVerifier.
type oidcVerifier struct {
	v *oidc.IDTokenVerifier
}

func (o oidcVerifier) Verify(ctx context.Context, raw string) (*Claims, error) {
	tok, err := o.v.Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("verifying id_token: %w", err)
	}
	var c struct {
		Email  string   `json:"email"`
		Groups []string `json:"groups"`
	}
	if err := tok.Claims(&c); err != nil {
		return nil, fmt.Errorf("decoding id_token claims: %w", err)
	}
	return &Claims{Subject: tok.Subject, Email: c.Email, Groups: c.Groups}, nil
}

// oidcOAuthFlow adapts oauth2.Config + an id_token verifier into oauthFlow.
type oidcOAuthFlow struct {
	conf *oauth2.Config
}

func (f oidcOAuthFlow) authCodeURL(state, challenge string) string {
	return f.conf.AuthCodeURL(state,
		oauth2.SetAuthURLParam("code_challenge", challenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)
}

func (f oidcOAuthFlow) exchange(ctx context.Context, code, verifier string) (string, error) {
	tok, err := f.conf.Exchange(ctx, code, oauth2.SetAuthURLParam("code_verifier", verifier))
	if err != nil {
		return "", fmt.Errorf("exchanging authorization code: %w", err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return "", fmt.Errorf("token response carried no id_token")
	}
	return raw, nil
}

// newOIDCProvider discovers the issuer (with a short retry so prospectd can
// start moments before the IdP finishes coming up) and wires the verifier and
// browser flow.
func newOIDCProvider(ctx context.Context, cfg Config) (*oidcProvider, error) {
	var (
		provider *oidc.Provider
		err      error
	)
	deadline := time.Now().Add(20 * time.Second)
	for {
		provider, err = oidc.NewProvider(ctx, cfg.Issuer)
		if err == nil {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, fmt.Errorf("discovering OIDC issuer %s: %w", cfg.Issuer, err)
		}
		time.Sleep(500 * time.Millisecond)
	}

	verifier := provider.Verifier(&oidc.Config{ClientID: cfg.ClientID})

	conf := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  cfg.RedirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "email", "groups", "profile"},
	}

	return &oidcProvider{
		verifier: oidcVerifier{v: verifier},
		flow:     oidcOAuthFlow{conf: conf},
	}, nil
}
