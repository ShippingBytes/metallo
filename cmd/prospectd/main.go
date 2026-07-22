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

	"github.com/gianarb/prospect/internal/actions"
	"github.com/gianarb/prospect/internal/api"
	"github.com/gianarb/prospect/internal/auth"
	"github.com/gianarb/prospect/internal/discovery"
	"github.com/gianarb/prospect/internal/inventory"
	"github.com/gianarb/prospect/internal/observability"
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

	// --- Phase 3: reconciler + action engine (docs/03-roadmap.md Phase 3) ---
	reconcileInterval := fs.Duration("reconcile-interval", 30*time.Second,
		"reconciler tick interval (server mode)")
	autoInspect := fs.Bool("auto-inspect", envOr("PROSPECT_AUTO_INSPECT", "true") != "false",
		"automatically boot discovered hosts into the inspection ramdisk (env PROSPECT_AUTO_INSPECT=false to disable)")
	engineWorkers := fs.Int("action-workers", 2, "concurrent action-engine workers")
	bmcUser := fs.String("bmc-user", envOr("PROSPECT_BMC_USER", ""),
		"BMC username the action engine authenticates with (env PROSPECT_BMC_USER); interim single credential set until BMCCredential sets land")
	bmcPass := fs.String("bmc-pass", envOr("PROSPECT_BMC_PASS", ""),
		"BMC password for --bmc-user (env PROSPECT_BMC_PASS)")
	externalURL := fs.String("external-url", envOr("PROSPECT_EXTERNAL_URL", ""),
		"control-plane base URL as provisioning GUESTS reach it, baked into boot media (e.g. http://10.0.2.2:8420 in the QEMU lab)")
	localURL := fs.String("local-url", envOr("PROSPECT_LOCAL_URL", ""),
		"base URL BMCs fetch boot ISOs from (defaults to --external-url)")
	buildScript := fs.String("ramdisk-build-script", envOr("PROSPECT_RAMDISK_BUILD_SCRIPT", "ramdisk/build-iso.sh"),
		"path to the boot-ISO builder script (interim until the ramdisk ships as an OCI artifact — docs/02 §4b)")
	engineWorkDir := fs.String("action-work-dir", "", "scratch dir for built ISOs and seed tars (default: under the OS temp dir)")
	inspectTimeout := fs.Duration("inspect-timeout", 20*time.Minute, "inspect action: boot-to-manifest timeout")
	provisionTimeout := fs.Duration("provision-timeout", 30*time.Minute, "provision action: boot-to-terminal-report timeout")
	actionTTL := fs.Duration("action-ttl", time.Hour,
		"how long an action may stay running before the stale-action sweeper reaps it as failed (crash-safety net; must exceed --inspect-timeout/--provision-timeout)")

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

	// obs is non-nil only in server/all mode (see below): it backs the HTTP
	// tracing middleware, the /metrics endpoint, and the scan counters that
	// scanRunner records. Agent-only processes stay observability-free for
	// this phase — they run no HTTP API and no scans.
	var obs *observability.Providers

	// engine/reconciler are built in server/all mode below and started once
	// the signal context exists (they stop on the same shutdown signal the
	// HTTP server does).
	var engine *actions.Engine
	var reconciler *actions.Reconciler

	// Server/all mode owns the control-plane state: connect to Postgres
	// (fail fast if unreachable), build the inventory service and the
	// discovery-backed scan runner, and mount the operator UI.
	if modeNeedsStore(*mode) {
		// Observability first (docs/02-architecture.md §7): OTLP endpoint
		// comes from the standard OTEL_EXPORTER_OTLP_ENDPOINT env var (or is
		// simply unset, in which case Setup runs offline — traces are
		// created but never exported, metrics stay local to /metrics). No
		// network I/O happens here either way, so this never blocks startup.
		obsCtx, obsCancel := context.WithTimeout(context.Background(), 10*time.Second)
		p, err := observability.Setup(obsCtx, observability.Config{
			ServiceName: "prospectd",
			Version:     version.Version,
		})
		obsCancel()
		if err != nil {
			return fmt.Errorf("setting up observability: %w", err)
		}
		obs = p
		// Deferred rather than called at the bottom of run(): this way every
		// return path out of run() (including early errors below) still
		// flushes and releases the tracer/meter providers.
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := obs.Shutdown(shutdownCtx); err != nil {
				logger.Warn("observability shutdown", slog.String("error", err.Error()))
			}
		}()
		logger.Info("observability configured",
			slog.String("otlp_endpoint", envOr("OTEL_EXPORTER_OTLP_ENDPOINT", "(unset: offline)")),
		)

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
		cfg.Metrics = obs.Metrics
		cfg.Runner = &scanRunner{inv: inv, logger: logger, timeout: *scanTimeout, metrics: obs.Metrics}
		cfg.UI = ui.Handler(cfg)

		// prospect_hosts_by_state (docs/02-architecture.md §7): backed by
		// store.CountHostsByState, a COUNT(*)...GROUP BY state — cheap enough
		// to run on every Prometheus scrape.
		if _, err := obs.RegisterHostsByState(func() map[string]int {
			gaugeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			counts, err := st.CountHostsByState(gaugeCtx)
			if err != nil {
				logger.Warn("hosts-by-state gauge query failed", slog.String("error", err.Error()))
				return nil
			}
			return counts
		}); err != nil {
			return fmt.Errorf("registering hosts-by-state gauge: %w", err)
		}

		// --- Phase 3: action engine + reconciler (server-side control loop) ---
		engine = actions.NewEngine(actions.Config{
			Store:            st,
			Logger:           logger,
			Workers:          *engineWorkers,
			BMCUsername:      *bmcUser,
			BMCPassword:      *bmcPass,
			BuildISOScript:   *buildScript,
			WorkDir:          *engineWorkDir,
			ExternalURL:      *externalURL,
			LocalURL:         *localURL,
			InspectTimeout:   *inspectTimeout,
			ProvisionTimeout: *provisionTimeout,
			ActionTTL:        *actionTTL,
		})
		cfg.BootAssets = engine.BootAssetsHandler()
		reconciler = actions.NewReconciler(actions.ReconcilerConfig{
			Store:       st,
			Logger:      logger,
			Interval:    *reconcileInterval,
			AutoInspect: *autoInspect,
		})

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

	// finalHandler is what actually gets served: in server/all mode, the API
	// router is wrapped in OTel HTTP tracing (server spans per request) and
	// /metrics is mounted alongside it on the SAME listener, outside that
	// tracing wrapper and outside cfg.Auth's RBAC chokepoint — a Prometheus
	// scrape target is conventionally unauthenticated on a private network,
	// but this is a Phase 1 shortcut, not a considered posture: scrape auth
	// (mTLS, a network policy, or a bearer token check) is a TODO before
	// this listener is reachable from anywhere but a trusted metrics
	// collector. Agent-only mode (obs == nil) serves the router unwrapped.
	finalHandler := handler
	if obs != nil {
		finalHandler = obs.HTTPMiddleware(handler, "prospectd.api")

		mux := http.NewServeMux()
		mux.Handle("/metrics", obs.MetricsHandler())
		mux.Handle("/", finalHandler)
		finalHandler = mux
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           finalHandler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The Phase 3 control loop: the engine claims and executes queued
	// actions; the reconciler ticks the fleet (auto-inspect, rule
	// evaluation, provision enqueue). Both stop on the shutdown signal.
	if engine != nil {
		go engine.Run(ctx)
	}
	if reconciler != nil {
		go reconciler.Run(ctx)
	}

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
