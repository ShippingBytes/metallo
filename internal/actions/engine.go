package actions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/shippingbytes/metallo/internal/bmc"
	"github.com/shippingbytes/metallo/internal/store"
)

// Config configures the action Engine. Zero values get sensible defaults in
// NewEngine; only Store, ExternalURL, and BuildISOScript are required for
// the engine to actually execute work.
type Config struct {
	Store  Store
	Logger *slog.Logger

	// Workers is the number of concurrent action executors (default 2 — the
	// fleet e2e provisions two nodes in parallel).
	Workers int
	// PollInterval is how often an idle worker probes the queue (default 2s).
	PollInterval time.Duration

	// BMC credentials the engine uses for every Redfish call. Interim: one
	// credential set per server process (flags --bmc-user/--bmc-pass) until
	// the BMCCredential sets from docs/02-architecture.md §2 land; the
	// discovery scan takes per-request credentials the same way today.
	BMCUsername string
	BMCPassword string
	// BMCInsecure skips TLS verification — BMCs ship self-signed certs.
	BMCInsecure bool
	// BMCTimeout bounds each Redfish call (default 30s).
	BMCTimeout time.Duration

	// BuildISOScript is the path to ramdisk/build-iso.sh. Shelling out to
	// the repo's ISO builder is the documented interim until the ramdisk
	// ships as a signed OCI artifact pulled by agents (docs/02-architecture.md
	// §4b); the script needs the nix devShell env (METALLO_KERNEL etc.).
	BuildISOScript string
	// WorkDir is scratch space for built ISOs and seed tars (default: a
	// metallo-actions dir under os.TempDir()).
	WorkDir string

	// ExternalURL is the control-plane base URL as provisioning *guests*
	// reach it (baked into boot media as metallo.server=...). In the QEMU
	// slirp lab this is http://10.0.2.2:<port>.
	ExternalURL string
	// LocalURL is the base URL the *BMC* fetches boot ISOs from (sushy
	// downloads the ISO from the host network). Defaults to ExternalURL.
	LocalURL string

	// InspectTimeout bounds mint→manifest for one inspect boot (default
	// 20m — TCG guests boot slowly).
	InspectTimeout time.Duration
	// ProvisionTimeout bounds boot→terminal status report for one provision
	// (default 30m).
	ProvisionTimeout time.Duration
	// RebootDelaySeconds is baked into provisioning media as
	// metallo.reboot_delay: the agent's pause between reporting success and
	// rebooting — the control plane's window to flip boot config on BMCs
	// that ignore one-shot overrides (the measured sushy quirk,
	// docs/notes/provisioning-contract.md). Default 5.
	RebootDelaySeconds int
	// InspectTokenTTL is the lifetime of engine-minted inspection tokens
	// (default 2h).
	InspectTokenTTL time.Duration

	// ActionTTL is how long an action may stay "running" before the
	// stale-action sweeper reaps it as failed (default 1h). The in-process
	// InspectTimeout/ProvisionTimeout only bound a live worker; this is the
	// crash-safety net that frees hosts stuck behind an action whose worker
	// died. Must be > max(InspectTimeout, ProvisionTimeout) so it never
	// preempts live work.
	ActionTTL time.Duration
	// ReapInterval is how often the sweeper probes for stale running actions
	// (default 1m).
	ReapInterval time.Duration
}

// Engine claims queued actions from the Postgres work queue (FOR UPDATE
// SKIP LOCKED) and executes them: inspect and provision, each a scripted
// BMC + boot-media choreography with an append-only step log
// (docs/02-architecture.md §4). One engine runs per server process; workers
// within it (and engines in other replicas) coordinate purely through the
// queue's row locks.
type Engine struct {
	cfg    Config
	logger *slog.Logger
	assets *assetRegistry
}

// NewEngine builds an Engine, applying defaults.
func NewEngine(cfg Config) *Engine {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 2
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.BMCTimeout <= 0 {
		cfg.BMCTimeout = 30 * time.Second
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = os.TempDir() + "/metallo-actions"
	}
	if cfg.LocalURL == "" {
		cfg.LocalURL = cfg.ExternalURL
	}
	if cfg.InspectTimeout <= 0 {
		cfg.InspectTimeout = 20 * time.Minute
	}
	if cfg.ProvisionTimeout <= 0 {
		cfg.ProvisionTimeout = 30 * time.Minute
	}
	if cfg.RebootDelaySeconds <= 0 {
		cfg.RebootDelaySeconds = 5
	}
	if cfg.InspectTokenTTL <= 0 {
		cfg.InspectTokenTTL = 2 * time.Hour
	}
	if cfg.ActionTTL <= 0 {
		cfg.ActionTTL = time.Hour
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = time.Minute
	}
	return &Engine{cfg: cfg, logger: cfg.Logger, assets: newAssetRegistry()}
}

// BootAssetsHandler serves the engine's per-action boot assets; mount it at
// /boot/ on the main listener (see assetRegistry).
func (e *Engine) BootAssetsHandler() http.Handler {
	return e.assets.Handler()
}

// Run starts the worker pool and blocks until ctx is cancelled. In-flight
// actions run to completion or ctx cancellation, whichever comes first (a
// cancelled action is finished as failed so it never sticks in "running").
func (e *Engine) Run(ctx context.Context) {
	if err := os.MkdirAll(e.cfg.WorkDir, 0o755); err != nil {
		e.logger.Error("action engine: cannot create work dir", slog.String("dir", e.cfg.WorkDir), slog.String("error", err.Error()))
	}
	e.logger.Info("action engine started",
		slog.Int("workers", e.cfg.Workers),
		slog.String("work_dir", e.cfg.WorkDir),
		slog.String("external_url", e.cfg.ExternalURL),
	)
	done := make(chan struct{})
	for i := 0; i < e.cfg.Workers; i++ {
		go func(worker int) {
			defer func() { done <- struct{}{} }()
			e.workerLoop(ctx, worker)
		}(i)
	}
	go func() {
		defer func() { done <- struct{}{} }()
		e.reapLoop(ctx)
	}()
	for i := 0; i < e.cfg.Workers+1; i++ {
		<-done
	}
	e.logger.Info("action engine stopped")
}

func (e *Engine) workerLoop(ctx context.Context, worker int) {
	for {
		if ctx.Err() != nil {
			return
		}
		a, err := e.cfg.Store.ClaimQueuedAction(ctx)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
				e.logger.Error("claiming action", slog.String("error", err.Error()))
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(e.cfg.PollInterval):
			}
			continue
		}
		e.execute(ctx, worker, a)
	}
}

// reapLoop periodically sweeps running actions older than ActionTTL, flipping
// them to failed. Crash-safety net for actions whose worker died mid-execution
// (see Config.ActionTTL). Exits on ctx cancellation.
func (e *Engine) reapLoop(ctx context.Context) {
	ticker := time.NewTicker(e.cfg.ReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := e.reapOnce(ctx); err != nil && ctx.Err() == nil {
				e.logger.Error("reaping stale actions", slog.String("error", err.Error()))
			}
		}
	}
}

// reapOnce runs one sweep and logs each reaped action. Split out so tests can
// drive a single tick without spinning a goroutine.
func (e *Engine) reapOnce(ctx context.Context) error {
	reaped, err := e.cfg.Store.ReapStaleActions(ctx, e.cfg.ActionTTL)
	if err != nil {
		return err
	}
	for _, a := range reaped {
		e.logger.Warn("reaped stale action",
			slog.String("action_id", a.ID.String()),
			slog.String("action_type", a.Type),
			slog.String("host_id", a.HostID.String()),
			slog.Duration("ttl", e.cfg.ActionTTL),
		)
	}
	return nil
}

// execute runs one claimed action to a terminal status.
func (e *Engine) execute(ctx context.Context, worker int, a store.Action) {
	log := e.logger.With(
		slog.String("action_id", a.ID.String()),
		slog.String("action_type", a.Type),
		slog.String("host_id", a.HostID.String()),
		slog.Int("worker", worker),
	)
	log.Info("action claimed")

	r := &run{engine: e, action: a, log: log}
	var err error
	switch a.Type {
	case store.ActionTypeInspect:
		err = e.executeInspect(ctx, r)
	case store.ActionTypeProvision:
		err = e.executeProvision(ctx, r)
	default:
		err = fmt.Errorf("unknown action type %q", a.Type)
	}

	if err != nil {
		msg := err.Error()
		if _, ferr := e.cfg.Store.FinishAction(context.WithoutCancel(ctx), a.ID, store.ActionFailed, &msg); ferr != nil {
			log.Error("recording action failure", slog.String("error", ferr.Error()))
		}
		log.Warn("action failed", slog.String("error", msg))
		return
	}
	if _, ferr := e.cfg.Store.FinishAction(context.WithoutCancel(ctx), a.ID, store.ActionSucceeded, nil); ferr != nil {
		log.Error("recording action success", slog.String("error", ferr.Error()))
	}
	log.Info("action succeeded")
}

// run bundles the per-action context every executor step needs.
type run struct {
	engine *Engine
	action store.Action
	log    *slog.Logger
}

// step appends one entry to the action's append-only step log and mirrors
// it to the server log.
func (r *run) step(ctx context.Context, step, detail string) {
	if _, err := r.engine.cfg.Store.AppendActionStep(context.WithoutCancel(ctx), r.action.ID, step, detail); err != nil {
		r.log.Error("appending action step", slog.String("step", step), slog.String("error", err.Error()))
	}
	r.log.Info("action step", slog.String("step", step), slog.String("detail", detail))
}

// failStep records the failing step in the log and returns the error that
// fails the action, prefixed with the step name so the terminal error names
// where it died.
func (r *run) failStep(ctx context.Context, step string, err error) error {
	r.step(ctx, step, "FAILED: "+err.Error())
	return fmt.Errorf("%s: %w", step, err)
}

// --- shared choreography -----------------------------------------------------

// connectBMC opens an authenticated Redfish connection to the host's BMC
// using the engine's credential set.
func (e *Engine) connectBMC(ctx context.Context, h store.Host) (*bmc.Connection, error) {
	return bmc.Connect(ctx, bmc.ConnectConfig{
		Endpoint: h.Endpoint,
		Username: e.cfg.BMCUsername,
		Password: e.cfg.BMCPassword,
		Insecure: e.cfg.BMCInsecure || strings.HasPrefix(h.Endpoint, "https://"),
		Timeout:  e.cfg.BMCTimeout,
	})
}

// buildISO shells out to ramdisk/build-iso.sh (interim until the ramdisk is
// an OCI artifact — see Config.BuildISOScript) to produce a boot ISO whose
// kernel cmdline carries the server URL, the per-action token, and any
// extra (provision-mode) parameters.
func (e *Engine) buildISO(ctx context.Context, isoPath, token, extraCmdline string) error {
	if e.cfg.BuildISOScript == "" {
		return errors.New("no ISO build script configured (--ramdisk-build-script)")
	}
	if e.cfg.ExternalURL == "" {
		return errors.New("no external URL configured (--external-url): guests could not reach the control plane")
	}
	cmd := exec.CommandContext(ctx, e.cfg.BuildISOScript, e.cfg.ExternalURL, isoPath, token)
	cmd.Env = append(os.Environ(), "METALLO_CMDLINE_EXTRA="+extraCmdline)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s failed: %w (output tail: %s)", e.cfg.BuildISOScript, err, tail(string(out), 800))
	}
	return nil
}

// bootFromISO is the shared BMC dance for both action types: insert the ISO
// as virtual media, set a one-shot CD boot override, and power the host on
// (power-cycling if it is already running) — exactly the sequence
// `metallod inspect` drives and provision-e2e.sh proved.
func (e *Engine) bootFromISO(ctx context.Context, conn *bmc.Connection, systemID, isoURL string) error {
	if err := conn.InsertVirtualMedia(ctx, systemID, isoURL); err != nil {
		return fmt.Errorf("insert virtual media: %w", err)
	}
	if err := conn.SetBootOverride(ctx, systemID, bmc.BootCD, true); err != nil {
		return fmt.Errorf("set boot override cd: %w", err)
	}
	state, err := conn.PowerState(ctx, systemID)
	if err != nil {
		return fmt.Errorf("read power state: %w", err)
	}
	if strings.EqualFold(state, "On") {
		if err := conn.PowerCycle(ctx, systemID); err != nil {
			return fmt.Errorf("power cycle: %w", err)
		}
	} else if err := conn.PowerOn(ctx, systemID); err != nil {
		return fmt.Errorf("power on: %w", err)
	}
	return nil
}

// --- small helpers -----------------------------------------------------------

// randSecret returns n bytes of hex randomness — boot tokens and asset URL
// secrets.
func randSecret(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}
