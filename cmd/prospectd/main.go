// Command prospectd is the single Prospect binary, runnable as the control
// plane (--mode=server), an agent adjacent to a management network
// (--mode=agent), or both in one process for small deployments
// (--mode=all, the default). See docs/02-architecture.md §1 (Deployment
// shape).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gianarb/prospect/internal/api"
	"github.com/gianarb/prospect/internal/auth"
	"github.com/gianarb/prospect/internal/discovery"
	"github.com/gianarb/prospect/internal/inventory"
	"github.com/gianarb/prospect/internal/store"
	"github.com/gianarb/prospect/internal/ui"
	"github.com/gianarb/prospect/internal/version"
)

// modeNeedsStore reports whether a mode runs the control plane and therefore
// needs Postgres, the inventory service, and the operator UI. Agent mode
// talks to BMCs and the server, not the database.
func modeNeedsStore(mode string) bool {
	return mode == "server" || mode == "all"
}

// envOr returns the value of environment variable key, or def if unset.
func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

// redactDSN strips any password from a Postgres URL so it is safe to log or
// include in an error message (docs/02-architecture.md §6: never log secrets).
func redactDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return "<unparseable dsn>"
	}
	if u.User != nil {
		if _, hasPW := u.User.Password(); hasPW {
			u.User = url.UserPassword(u.User.Username(), "xxxxx")
		}
	}
	return u.Redacted()
}

// defaultRedirectURL returns explicit if set, otherwise derives the OIDC
// callback URL from the HTTP listen address (":8420" -> 127.0.0.1:8420). The
// derived URL must match a redirect URI registered with the issuer.
func defaultRedirectURL(explicit, listen string) string {
	if explicit != "" {
		return explicit
	}
	host := listen
	if strings.HasPrefix(host, ":") {
		host = "127.0.0.1" + host
	}
	return "http://" + host + "/callback"
}

// splitCSV splits a comma-separated flag value into trimmed, non-empty items.
func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// validModes are the accepted values for --mode.
var validModes = map[string]bool{
	"server": true,
	"agent":  true,
	"all":    true,
}

func main() {
	args := os.Args[1:]

	// Subcommand dispatch. Serve remains the default when no subcommand (or
	// a leading flag) is given, preserving existing behavior.
	if len(args) > 0 && args[0] == "scan" {
		if err := runScan(args[1:], os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "prospectd scan:", err)
			os.Exit(1)
		}
		return
	}

	if len(args) > 0 && args[0] == "inspect" {
		if err := runInspect(args[1:], os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "prospectd inspect:", err)
			os.Exit(1)
		}
		return
	}

	if err := run(args, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "prospectd:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout *os.File) error {
	fs := flag.NewFlagSet("prospectd", flag.ContinueOnError)
	mode := fs.String("mode", "all", "operating mode: server|agent|all")
	listen := fs.String("listen", ":8420", "HTTP listen address")
	logLevel := fs.String("log-level", "info", "log level: debug|info|warn|error")
	dbURL := fs.String("db-url", envOr("PROSPECT_DB_URL", store.DefaultDSN),
		"Postgres connection URL (env PROSPECT_DB_URL)")
	scanTimeout := fs.Duration("scan-timeout", discovery.DefaultTimeout, "per-probe scan timeout")

	// --- auth (docs/02-architecture.md §6): OIDC RP, enabled by default ---
	authMode := fs.String("auth", envOr("PROSPECT_AUTH", "enabled"),
		"authentication: enabled|disabled (env PROSPECT_AUTH). disabled = everyone is an anonymous admin (lab only)")
	oidcIssuer := fs.String("oidc-issuer", envOr("PROSPECT_OIDC_ISSUER", ""),
		"OIDC issuer URL (env PROSPECT_OIDC_ISSUER); required when auth is enabled")
	oidcClientID := fs.String("oidc-client-id", envOr("PROSPECT_OIDC_CLIENT_ID", "prospect-ui"),
		"OIDC public client id (env PROSPECT_OIDC_CLIENT_ID)")
	oidcClientSecret := fs.String("oidc-client-secret", envOr("PROSPECT_OIDC_CLIENT_SECRET", ""),
		"OIDC client secret (env PROSPECT_OIDC_CLIENT_SECRET); empty for a public PKCE client")
	oidcRedirectURL := fs.String("oidc-redirect-url", envOr("PROSPECT_OIDC_REDIRECT_URL", ""),
		"OIDC callback URL (env PROSPECT_OIDC_REDIRECT_URL); defaults to http://<listen>/callback")
	adminGroup := fs.String("auth-admin-group", envOr("PROSPECT_AUTH_ADMIN_GROUP", "prospect-admins"),
		"OIDC group mapped to the admin role (env PROSPECT_AUTH_ADMIN_GROUP)")
	viewerGroup := fs.String("auth-viewer-group", envOr("PROSPECT_AUTH_VIEWER_GROUP", "prospect-viewers"),
		"OIDC group mapped to the viewer role (env PROSPECT_AUTH_VIEWER_GROUP)")
	adminEmails := fs.String("auth-admin-email", envOr("PROSPECT_AUTH_ADMIN_EMAIL", ""),
		"comma-separated emails mapped to admin (env PROSPECT_AUTH_ADMIN_EMAIL); for IdPs whose users carry no groups (e.g. dex static passwords)")
	viewerEmails := fs.String("auth-viewer-email", envOr("PROSPECT_AUTH_VIEWER_EMAIL", ""),
		"comma-separated emails mapped to viewer (env PROSPECT_AUTH_VIEWER_EMAIL)")
	secureCookies := fs.Bool("auth-secure-cookies", envOr("PROSPECT_AUTH_SECURE_COOKIES", "") == "true",
		"set Secure on session cookies (env PROSPECT_AUTH_SECURE_COOKIES=true); enable behind TLS")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if !validModes[*mode] {
		return fmt.Errorf("invalid --mode %q: must be one of server, agent, all", *mode)
	}

	if *authMode != "enabled" && *authMode != "disabled" {
		return fmt.Errorf("invalid --auth %q: must be enabled or disabled", *authMode)
	}
	authDisabled := *authMode == "disabled"
	if !authDisabled && *oidcIssuer == "" && modeNeedsStore(*mode) {
		return fmt.Errorf("auth is enabled but --oidc-issuer is unset: set --oidc-issuer/PROSPECT_OIDC_ISSUER, or pass --auth=disabled for a lab")
	}

	level, err := parseLogLevel(*logLevel)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{
		Level: level,
	}))
	slog.SetDefault(logger)

	logger.Info("starting prospectd",
		slog.String("mode", *mode),
		slog.String("listen", *listen),
		slog.String("version", version.Version),
		slog.String("commit", version.Commit),
	)

	cfg := api.Config{
		Mode:    *mode,
		Version: version.Version,
		Commit:  version.Commit,
		Logger:  logger,
	}

	// Server/all mode owns the control-plane state: connect to Postgres
	// (fail fast if unreachable), build the inventory service and the
	// discovery-backed scan runner, and mount the operator UI.
	if modeNeedsStore(*mode) {
		startupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		st, err := store.New(startupCtx, *dbURL)
		cancel()
		if err != nil {
			return fmt.Errorf("connecting to Postgres at %s: %w (start one with hack/dev/postgres.sh start, or set --db-url/PROSPECT_DB_URL)",
				redactDSN(*dbURL), err)
		}
		defer st.Close()
		logger.Info("connected to database", slog.String("dsn", redactDSN(*dbURL)))

		inv := inventory.New(st)
		cfg.Store = st
		cfg.Runner = &scanRunner{inv: inv, logger: logger, timeout: *scanTimeout}
		cfg.UI = ui.Handler(cfg)

		authCtx, authCancel := context.WithTimeout(context.Background(), 30*time.Second)
		authn, err := auth.New(authCtx, auth.Config{
			Disabled:     authDisabled,
			Issuer:       *oidcIssuer,
			ClientID:     *oidcClientID,
			ClientSecret: *oidcClientSecret,
			RedirectURL:  defaultRedirectURL(*oidcRedirectURL, *listen),
			Roles: auth.RoleMapper{
				AdminGroup:   *adminGroup,
				ViewerGroup:  *viewerGroup,
				AdminEmails:  splitCSV(*adminEmails),
				ViewerEmails: splitCSV(*viewerEmails),
			},
			AdminPaths:    []string{"/api/v1/audit"},
			SessionKey:    os.Getenv("PROSPECT_SESSION_KEY"),
			SecureCookies: *secureCookies,
			Logger:        logger,
		})
		authCancel()
		if err != nil {
			return err
		}
		cfg.Auth = authn
		logger.Info("auth configured",
			slog.Bool("enabled", authn.Enabled()),
			slog.String("issuer", *oidcIssuer),
			slog.String("client_id", *oidcClientID),
		)
	}

	handler := api.Router(cfg)

	srv := &http.Server{
		Addr:              *listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() {
		logger.Info("http server listening", slog.String("addr", *listen))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-serveErr:
		if err != nil {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	logger.Info("prospectd stopped")
	return nil
}

func parseLogLevel(s string) (slog.Level, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(s)); err != nil {
		return 0, fmt.Errorf("invalid --log-level %q: %w", s, err)
	}
	return level, nil
}
