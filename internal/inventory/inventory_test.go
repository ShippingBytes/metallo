package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/gianarb/prospect/internal/store"
)

// fakeHostStore is an in-memory hostStore for unit-testing Service without
// Postgres.
type fakeHostStore struct {
	upserted []store.UpsertHostParams
	finished []store.FinishScanParams
	err      error
}

func (f *fakeHostStore) UpsertHost(ctx context.Context, p store.UpsertHostParams) (store.Host, error) {
	if f.err != nil {
		return store.Host{}, f.err
	}
	f.upserted = append(f.upserted, p)
	return store.Host{Endpoint: p.Endpoint, SystemID: p.SystemID}, nil
}

func (f *fakeHostStore) FinishScan(ctx context.Context, p store.FinishScanParams) (store.Scan, error) {
	f.finished = append(f.finished, p)
	return store.Scan{ID: p.ID, Status: p.Status}, nil
}

func TestRecordScanResults(t *testing.T) {
	fs := &fakeHostStore{}
	svc := New(fs)
	scanID := uuid.New()

	results := ScanResults{
		{
			Endpoint:       "https://10.0.0.5",
			RedfishVersion: "1.9.0",
			Systems: []SystemResult{
				{SystemID: "System.Embedded.1", Vendor: "Dell", Model: "R650", Raw: json.RawMessage(`{"a":1}`)},
			},
		},
		{
			Endpoint:       "https://10.0.0.6",
			RedfishVersion: "1.9.0",
			Systems: []SystemResult{
				{SystemID: "1"},
				{SystemID: "2"},
			},
		},
	}

	if err := svc.RecordScanResults(context.Background(), scanID, results); err != nil {
		t.Fatalf("RecordScanResults: %v", err)
	}

	if len(fs.upserted) != 3 {
		t.Fatalf("upserted %d hosts, want 3", len(fs.upserted))
	}
	if fs.upserted[0].Endpoint != "https://10.0.0.5" || fs.upserted[0].SystemID != "System.Embedded.1" {
		t.Fatalf("unexpected first upsert: %+v", fs.upserted[0])
	}
	if fs.upserted[0].Vendor == nil || *fs.upserted[0].Vendor != "Dell" {
		t.Fatalf("vendor not carried through: %+v", fs.upserted[0])
	}

	if len(fs.finished) != 1 {
		t.Fatalf("FinishScan called %d times, want 1", len(fs.finished))
	}
	got := fs.finished[0]
	if got.ID != scanID || got.Status != "completed" || got.FoundEndpoints != 2 || got.FoundSystems != 3 {
		t.Fatalf("unexpected FinishScan params: %+v", got)
	}
}

func TestRecordScanResultsUpsertError(t *testing.T) {
	fs := &fakeHostStore{err: errors.New("db down")}
	svc := New(fs)

	results := ScanResults{{Endpoint: "https://10.0.0.5", Systems: []SystemResult{{SystemID: "1"}}}}
	err := svc.RecordScanResults(context.Background(), uuid.New(), results)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestRecordScanFailure(t *testing.T) {
	fs := &fakeHostStore{}
	svc := New(fs)
	scanID := uuid.New()

	if err := svc.RecordScanFailure(context.Background(), scanID, errors.New("unreachable")); err != nil {
		t.Fatalf("RecordScanFailure: %v", err)
	}
	if len(fs.finished) != 1 {
		t.Fatalf("FinishScan called %d times, want 1", len(fs.finished))
	}
	got := fs.finished[0]
	if got.Status != "failed" || got.Error == nil || *got.Error != "unreachable" {
		t.Fatalf("unexpected FinishScan params: %+v", got)
	}
}

func TestStrPtr(t *testing.T) {
	if strPtr("") != nil {
		t.Fatal("strPtr(\"\") should be nil")
	}
	if got := strPtr("x"); got == nil || *got != "x" {
		t.Fatalf("strPtr(\"x\") = %v", got)
	}
}
