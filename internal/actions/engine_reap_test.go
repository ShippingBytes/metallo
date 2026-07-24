package actions

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// TestReapOnceFlipsStaleRunningActions covers the engine's stale-action
// sweeper: a running action whose started_at is past ActionTTL is reaped to
// failed, while a freshly-started one is left alone. This is the crash-safety
// net for actions whose worker died mid-execution (docs/02-architecture.md §4).
func TestReapOnceFlipsStaleRunningActions(t *testing.T) {
	f := newFakeStore()
	e := NewEngine(Config{Store: f, ActionTTL: time.Hour, ReapInterval: time.Minute})

	hostID := uuid.New()
	stale := store.Action{
		ID: uuid.New(), HostID: hostID, Type: store.ActionTypeInspect,
		Status: store.ActionRunning, CreatedBy: ReconcilerPrincipal,
		StartedAt: ptrTime(time.Now().Add(-2 * time.Hour)),
	}
	fresh := store.Action{
		ID: uuid.New(), HostID: hostID, Type: store.ActionTypeProvision,
		Status: store.ActionRunning, CreatedBy: ReconcilerPrincipal,
		StartedAt: ptrTime(time.Now().Add(-30 * time.Second)),
	}
	f.actions[stale.ID] = stale
	f.actions[fresh.ID] = fresh

	if err := e.reapOnce(context.Background()); err != nil {
		t.Fatalf("reapOnce: %v", err)
	}

	gotStale := f.actions[stale.ID]
	if gotStale.Status != store.ActionFailed {
		t.Fatalf("stale action status = %q, want failed", gotStale.Status)
	}
	if gotStale.Error == nil || *gotStale.Error == "" {
		t.Fatalf("stale action reaped without an error message")
	}
	if gotStale.FinishedAt == nil {
		t.Fatalf("stale action reaped without finished_at")
	}

	gotFresh := f.actions[fresh.ID]
	if gotFresh.Status != store.ActionRunning {
		t.Fatalf("fresh action status = %q, want running (must not be reaped)", gotFresh.Status)
	}
	if gotFresh.FinishedAt != nil {
		t.Fatalf("fresh action got a finished_at; should have been untouched")
	}
}

func ptrTime(t time.Time) *time.Time {
	return &t
}
