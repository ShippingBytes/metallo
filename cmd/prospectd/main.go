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
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gianarb/prospect/internal/api"
	"github.com/gianarb/prospect/internal/version"
)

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

	if err := fs.Parse(args); err != nil {
		return err
	}

	if !validModes[*mode] {
		return fmt.Errorf("invalid --mode %q: must be one of server, agent, all", *mode)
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

	handler := api.Router(api.Config{
		Mode:    *mode,
		Version: version.Version,
		Commit:  version.Commit,
		Logger:  logger,
	})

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
