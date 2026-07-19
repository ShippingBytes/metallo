package auth

import (
	"crypto/sha256"
	"log/slog"
	"net/http"
	"time"
)

// sessionTTL is how long a browser session cookie stays valid after login.
const sessionTTL = 8 * time.Hour

// oauthStateTTL bounds the login round-trip: the PKCE/state cookie is only
// valid briefly between /login and /callback.
const oauthStateTTL = 10 * time.Minute

// LoginHandler starts the OIDC authorization-code + PKCE flow: it mints a CSRF
// state and a PKCE verifier, seals them into a short-lived cookie, and
// redirects the browser to the issuer's authorization endpoint. Under
// --auth=disabled it just bounces to "/".
func (a *Authenticator) LoginHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.disabled {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}

		state, err := randToken(24)
		if err != nil {
			a.flowError(w, "generating state", err)
			return
		}
		verifier, err := randToken(32) // 43 base64url chars — valid PKCE verifier
		if err != nil {
			a.flowError(w, "generating PKCE verifier", err)
			return
		}
		challenge := s256Challenge(verifier)

		sealed, err := a.session.seal(oauthState{
			State:    state,
			Verifier: verifier,
			Expiry:   a.now().Add(oauthStateTTL).Unix(),
		})
		if err != nil {
			a.flowError(w, "sealing oauth state", err)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     oauthStateCookieName,
			Value:    sealed,
			Path:     "/",
			MaxAge:   int(oauthStateTTL.Seconds()),
			HttpOnly: true,
			Secure:   a.secure,
			SameSite: http.SameSiteLaxMode,
		})

		http.Redirect(w, r, a.oauth.authCodeURL(state, challenge), http.StatusFound)
	}
}

// CallbackHandler completes the flow: it validates state against the sealed
// cookie, exchanges the code (with the PKCE verifier) for an id_token, verifies
// it, resolves the role, and sets the session cookie. Login is audited.
func (a *Authenticator) CallbackHandler(st AuditStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.disabled {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}

		if e := r.URL.Query().Get("error"); e != "" {
			a.flowDenied(w, "issuer returned error: "+e)
			return
		}

		c, err := r.Cookie(oauthStateCookieName)
		if err != nil {
			a.flowDenied(w, "missing login state cookie (restart login)")
			return
		}
		var os oauthState
		if err := a.session.open(c.Value, &os); err != nil || a.now().Unix() >= os.Expiry {
			a.flowDenied(w, "invalid or expired login state (restart login)")
			return
		}
		a.clearCookie(w, oauthStateCookieName)

		if r.URL.Query().Get("state") != os.State {
			a.flowDenied(w, "state mismatch (possible CSRF)")
			return
		}

		code := r.URL.Query().Get("code")
		if code == "" {
			a.flowDenied(w, "no authorization code in callback")
			return
		}

		rawIDToken, err := a.oauth.exchange(r.Context(), code, os.Verifier)
		if err != nil {
			a.flowError(w, "code exchange", err)
			return
		}
		claims, err := a.verifier.Verify(r.Context(), rawIDToken)
		if err != nil {
			a.flowError(w, "verifying id_token", err)
			return
		}

		role := a.roles.Resolve(claims.Email, claims.Groups)
		sealed, err := a.session.seal(session{
			Subject: claims.Subject,
			Email:   claims.Email,
			Groups:  claims.Groups,
			Role:    role,
			Expiry:  a.now().Add(sessionTTL).Unix(),
		})
		if err != nil {
			a.flowError(w, "sealing session", err)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     sessionCookieName,
			Value:    sealed,
			Path:     "/",
			MaxAge:   int(sessionTTL.Seconds()),
			HttpOnly: true,
			Secure:   a.secure,
			SameSite: http.SameSiteLaxMode,
		})

		p := &Principal{Subject: claims.Subject, Email: claims.Email, Groups: claims.Groups, Role: role}
		a.RecordEvent(r.Context(), st, p.Name(), string(role), "login", http.StatusOK)
		if a.logger != nil {
			a.logger.Info("login", slog.String("principal", p.Name()), slog.String("role", string(role)))
		}

		http.Redirect(w, r, "/", http.StatusFound)
	}
}

// LogoutHandler clears the session cookie and audits the logout. Accepts both
// GET (a plain link) and POST.
func (a *Authenticator) LogoutHandler(st AuditStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, role := "unknown", ""
		if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
			if s, err := a.session.decodeSession(c.Value, a.now()); err == nil {
				p := &Principal{Subject: s.Subject, Email: s.Email, Role: s.Role}
				principal, role = p.Name(), string(s.Role)
			}
		}
		a.clearCookie(w, sessionCookieName)
		if !a.disabled {
			a.RecordEvent(r.Context(), st, principal, role, "logout", http.StatusOK)
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	}
}

func (a *Authenticator) flowError(w http.ResponseWriter, what string, err error) {
	if a.logger != nil {
		a.logger.Error("login flow error", slog.String("step", what), slog.String("error", err.Error()))
	}
	http.Error(w, "login failed: "+what, http.StatusBadGateway)
}

func (a *Authenticator) flowDenied(w http.ResponseWriter, msg string) {
	if a.logger != nil {
		a.logger.Warn("login flow denied", slog.String("reason", msg))
	}
	http.Error(w, "login denied: "+msg, http.StatusBadRequest)
}

// s256Challenge computes the RFC 7636 S256 PKCE code challenge for a verifier.
func s256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64URL(sum[:])
}
