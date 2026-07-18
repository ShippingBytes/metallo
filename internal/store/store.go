package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gianarb/prospect/internal/store/storedb"
)

// DefaultDSN is used when PROSPECT_DB_URL is unset, matching the port and
// database hack/dev/postgres.sh provisions for local dev.
const DefaultDSN = "postgres://127.0.0.1:5433/prospect?sslmode=disable"

// ErrNotFound is returned by Get* methods when no row matches.
var ErrNotFound = errors.New("store: not found")

// Store is the single entry point onto Postgres: a pool plus the
// sqlc-generated query methods, wrapped with domain-shaped Go types (plain
// uuid.UUID / time.Time / json.RawMessage) so callers in internal/api and
// internal/inventory never import pgtype or storedb directly.
type Store struct {
	pool *pgxpool.Pool
	q    *storedb.Queries
}

// New opens a pgx pool against dsn, applies any pending embedded migrations,
// and returns a ready Store. Call Close when done.
func New(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("creating pgx pool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging database: %w", err)
	}

	if err := migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, fmt.Errorf("applying migrations: %w", err)
	}

	return &Store{pool: pool, q: storedb.New(pool)}, nil
}

// Close releases the underlying connection pool.
func (s *Store) Close() {
	s.pool.Close()
}

// Ping checks connectivity, e.g. for a readiness probe.
func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

// --- Host ---

// Host is the domain-shaped view of a hosts row.
type Host struct {
	ID             uuid.UUID       `json:"id"`
	Endpoint       string          `json:"endpoint"`
	SystemID       string          `json:"system_id"`
	Vendor         *string         `json:"vendor"`
	Model          *string         `json:"model"`
	Serial         *string         `json:"serial"`
	PowerState     *string         `json:"power_state"`
	Health         *string         `json:"health"`
	BMCFirmware    *string         `json:"bmc_fw"`
	RedfishVersion *string         `json:"redfish_version"`
	State          string          `json:"state"`
	FirstSeen      time.Time       `json:"first_seen"`
	LastSeen       time.Time       `json:"last_seen"`
	Raw            json.RawMessage `json:"raw,omitempty"`
}

// UpsertHostParams is the input to UpsertHost.
type UpsertHostParams struct {
	Endpoint       string
	SystemID       string
	Vendor         *string
	Model          *string
	Serial         *string
	PowerState     *string
	Health         *string
	BMCFirmware    *string
	RedfishVersion *string
	Raw            json.RawMessage
}

// UpsertHost inserts a host, or on conflict (endpoint, system_id) updates
// its observed fields and last_seen. State is never touched here — lifecycle
// transitions belong to the reconciler (docs/02-architecture.md §2).
func (s *Store) UpsertHost(ctx context.Context, p UpsertHostParams) (Host, error) {
	row, err := s.q.UpsertHost(ctx, storedb.UpsertHostParams{
		Endpoint:       p.Endpoint,
		SystemID:       p.SystemID,
		Vendor:         p.Vendor,
		Model:          p.Model,
		Serial:         p.Serial,
		PowerState:     p.PowerState,
		Health:         p.Health,
		BmcFw:          p.BMCFirmware,
		RedfishVersion: p.RedfishVersion,
		Raw:            []byte(p.Raw),
	})
	if err != nil {
		return Host{}, fmt.Errorf("upserting host: %w", err)
	}
	return hostFromRow(row), nil
}

// ListHosts returns all hosts, most recently first-seen first.
func (s *Store) ListHosts(ctx context.Context) ([]Host, error) {
	rows, err := s.q.ListHosts(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing hosts: %w", err)
	}
	hosts := make([]Host, 0, len(rows))
	for _, r := range rows {
		hosts = append(hosts, hostFromRow(r))
	}
	return hosts, nil
}

// GetHost fetches a single host by id. Returns ErrNotFound if absent.
func (s *Store) GetHost(ctx context.Context, id uuid.UUID) (Host, error) {
	row, err := s.q.GetHost(ctx, toPgUUID(id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, ErrNotFound
		}
		return Host{}, fmt.Errorf("getting host: %w", err)
	}
	return hostFromRow(row), nil
}

func hostFromRow(r storedb.Host) Host {
	return Host{
		ID:             fromPgUUID(r.ID),
		Endpoint:       r.Endpoint,
		SystemID:       r.SystemID,
		Vendor:         r.Vendor,
		Model:          r.Model,
		Serial:         r.Serial,
		PowerState:     r.PowerState,
		Health:         r.Health,
		BMCFirmware:    r.BmcFw,
		RedfishVersion: r.RedfishVersion,
		State:          r.State,
		FirstSeen:      fromPgTimestamptz(r.FirstSeen),
		LastSeen:       fromPgTimestamptz(r.LastSeen),
		Raw:            json.RawMessage(r.Raw),
	}
}

// --- Scan ---

// Scan is the domain-shaped view of a scans row.
type Scan struct {
	ID             uuid.UUID  `json:"id"`
	Targets        []string   `json:"targets"`
	Status         string     `json:"status"`
	FoundEndpoints int        `json:"found_endpoints"`
	FoundSystems   int        `json:"found_systems"`
	Error          *string    `json:"error,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

// CreateScan inserts a new scan row in status "running".
func (s *Store) CreateScan(ctx context.Context, targets []string) (Scan, error) {
	row, err := s.q.CreateScan(ctx, targets)
	if err != nil {
		return Scan{}, fmt.Errorf("creating scan: %w", err)
	}
	return scanFromRow(row), nil
}

// FinishScanParams is the input to FinishScan.
type FinishScanParams struct {
	ID             uuid.UUID
	Status         string
	FoundEndpoints int
	FoundSystems   int
	Error          *string
}

// FinishScan records the terminal status, counters, and optional error for
// a scan, and stamps finished_at.
func (s *Store) FinishScan(ctx context.Context, p FinishScanParams) (Scan, error) {
	foundEndpoints := int32(p.FoundEndpoints)
	foundSystems := int32(p.FoundSystems)
	row, err := s.q.FinishScan(ctx, storedb.FinishScanParams{
		ID:             toPgUUID(p.ID),
		Status:         p.Status,
		FoundEndpoints: &foundEndpoints,
		FoundSystems:   &foundSystems,
		Error:          p.Error,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Scan{}, ErrNotFound
		}
		return Scan{}, fmt.Errorf("finishing scan: %w", err)
	}
	return scanFromRow(row), nil
}

// GetScan fetches a single scan by id. Returns ErrNotFound if absent.
func (s *Store) GetScan(ctx context.Context, id uuid.UUID) (Scan, error) {
	row, err := s.q.GetScan(ctx, toPgUUID(id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Scan{}, ErrNotFound
		}
		return Scan{}, fmt.Errorf("getting scan: %w", err)
	}
	return scanFromRow(row), nil
}

// ListScans returns all scans, most recently started first.
func (s *Store) ListScans(ctx context.Context) ([]Scan, error) {
	rows, err := s.q.ListScans(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing scans: %w", err)
	}
	scans := make([]Scan, 0, len(rows))
	for _, r := range rows {
		scans = append(scans, scanFromRow(r))
	}
	return scans, nil
}

func scanFromRow(r storedb.Scan) Scan {
	return Scan{
		ID:             fromPgUUID(r.ID),
		Targets:        r.Targets,
		Status:         r.Status,
		FoundEndpoints: derefInt32(r.FoundEndpoints),
		FoundSystems:   derefInt32(r.FoundSystems),
		Error:          r.Error,
		StartedAt:      fromPgTimestamptz(r.StartedAt),
		FinishedAt:     optionalTimestamptz(r.FinishedAt),
	}
}

// --- pgtype <-> domain conversions ---

func toPgUUID(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

func fromPgUUID(id pgtype.UUID) uuid.UUID {
	return uuid.UUID(id.Bytes)
}

func fromPgTimestamptz(t pgtype.Timestamptz) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.Time
}

func optionalTimestamptz(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	tt := t.Time
	return &tt
}

func derefInt32(p *int32) int {
	if p == nil {
		return 0
	}
	return int(*p)
}
