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

	"github.com/shippingbytes/metallo/internal/store/storedb"
)

// DefaultDSN is used when METALLO_DB_URL is unset, matching the port and
// database hack/dev/postgres.sh provisions for local dev.
const DefaultDSN = "postgres://127.0.0.1:5433/metallo?sslmode=disable"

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

	// Summary facts denormalized from the latest hardware_snapshots row by
	// inspection (internal/inventory.RecordInspection); nil/unset until the
	// host has been inspected at least once (docs/notes/inspection-contract.md).
	CPUArch     *string    `json:"cpu_arch"`
	CPUModel    *string    `json:"cpu_model"`
	CPUCores    *int       `json:"cpu_cores"`
	MemoryBytes *int64     `json:"memory_bytes"`
	DiskCount   *int       `json:"disk_count"`
	NICCount    *int       `json:"nic_count"`
	GPUCount    *int       `json:"gpu_count"`
	InspectedAt *time.Time `json:"inspected_at,omitempty"`

	// Phase 3 provisioning columns (migration 0004): the desired profile
	// (stamped by the reconciler when a rule matches, or set explicitly),
	// what is actually on the disk (set only by a successful provision
	// action), the rule-evaluation pin, and the labels map (freeform user
	// keys merged with the system-owned auto-derived keys — see
	// internal/inventory's label derivation).
	DesiredProfileID     *uuid.UUID        `json:"desired_profile_id,omitempty"`
	ProvisionedProfileID *uuid.UUID        `json:"provisioned_profile_id,omitempty"`
	Pinned               bool              `json:"pinned"`
	Labels               map[string]string `json:"labels"`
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
		CPUArch:        r.CpuArch,
		CPUModel:       r.CpuModel,
		CPUCores:       fromPgInt32Ptr(r.CpuCores),
		MemoryBytes:    r.MemoryBytes,
		DiskCount:      fromPgInt32Ptr(r.DiskCount),
		NICCount:       fromPgInt32Ptr(r.NicCount),
		GPUCount:       fromPgInt32Ptr(r.GpuCount),
		InspectedAt:    optionalTimestamptz(r.InspectedAt),

		DesiredProfileID:     optionalPgUUID(r.DesiredProfileID),
		ProvisionedProfileID: optionalPgUUID(r.ProvisionedProfileID),
		Pinned:               r.Pinned,
		Labels:               labelsFromJSON(r.Labels),
	}
}

// --- HardwareSnapshot ---

// Snapshot is the domain-shaped view of a hardware_snapshots row: one
// versioned inspection manifest for a host (docs/notes/inspection-contract.md).
type Snapshot struct {
	ID            uuid.UUID       `json:"id"`
	HostID        uuid.UUID       `json:"host_id"`
	TakenAt       time.Time       `json:"taken_at"`
	SchemaVersion int             `json:"schema_version"`
	Manifest      json.RawMessage `json:"manifest"`
}

// InsertSnapshotParams is the input to InsertSnapshot.
type InsertSnapshotParams struct {
	HostID        uuid.UUID
	SchemaVersion int
	Manifest      json.RawMessage
}

// InsertSnapshot stores a new versioned hardware-snapshot row for a host.
func (s *Store) InsertSnapshot(ctx context.Context, p InsertSnapshotParams) (Snapshot, error) {
	row, err := s.q.InsertSnapshot(ctx, storedb.InsertSnapshotParams{
		HostID:        toPgUUID(p.HostID),
		SchemaVersion: int32(p.SchemaVersion),
		Manifest:      []byte(p.Manifest),
	})
	if err != nil {
		return Snapshot{}, fmt.Errorf("inserting snapshot: %w", err)
	}
	return snapshotFromRow(row), nil
}

// ListSnapshotsByHost returns every snapshot for a host, newest first.
func (s *Store) ListSnapshotsByHost(ctx context.Context, hostID uuid.UUID) ([]Snapshot, error) {
	rows, err := s.q.ListSnapshotsByHost(ctx, toPgUUID(hostID))
	if err != nil {
		return nil, fmt.Errorf("listing snapshots for host %s: %w", hostID, err)
	}
	snaps := make([]Snapshot, 0, len(rows))
	for _, r := range rows {
		snaps = append(snaps, snapshotFromRow(r))
	}
	return snaps, nil
}

// GetLatestSnapshot returns the most recently taken snapshot for a host.
// Returns ErrNotFound if the host has never been inspected.
func (s *Store) GetLatestSnapshot(ctx context.Context, hostID uuid.UUID) (Snapshot, error) {
	row, err := s.q.GetLatestSnapshot(ctx, toPgUUID(hostID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Snapshot{}, ErrNotFound
		}
		return Snapshot{}, fmt.Errorf("getting latest snapshot for host %s: %w", hostID, err)
	}
	return snapshotFromRow(row), nil
}

// FindHostBySystemID looks up a host by case-insensitive match against
// system_id (docs/notes/inspection-contract.md: "Server matches
// lower(system_uuid) against lower(hosts.system_id)"). Returns ErrNotFound
// if no host matches.
func (s *Store) FindHostBySystemID(ctx context.Context, systemID string) (Host, error) {
	row, err := s.q.FindHostBySystemID(ctx, systemID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, ErrNotFound
		}
		return Host{}, fmt.Errorf("finding host by system id: %w", err)
	}
	return hostFromRow(row), nil
}

// UpdateHostFactsParams is the input to UpdateHostFacts.
type UpdateHostFactsParams struct {
	ID          uuid.UUID
	CPUArch     *string
	CPUModel    *string
	CPUCores    *int
	MemoryBytes *int64
	DiskCount   *int
	NICCount    *int
	GPUCount    *int
}

// UpdateHostFacts denormalizes inspection summary facts onto the host row
// and transitions state to "inspected" (from any prior state — re-inspection
// is allowed), stamping inspected_at. last_seen is untouched: that column is
// discovery's signal, not inspection's. Returns ErrNotFound if the host does
// not exist.
func (s *Store) UpdateHostFacts(ctx context.Context, p UpdateHostFactsParams) (Host, error) {
	row, err := s.q.UpdateHostFacts(ctx, storedb.UpdateHostFactsParams{
		ID:          toPgUUID(p.ID),
		CpuArch:     p.CPUArch,
		CpuModel:    p.CPUModel,
		CpuCores:    toPgInt32Ptr(p.CPUCores),
		MemoryBytes: p.MemoryBytes,
		DiskCount:   toPgInt32Ptr(p.DiskCount),
		NicCount:    toPgInt32Ptr(p.NICCount),
		GpuCount:    toPgInt32Ptr(p.GPUCount),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, ErrNotFound
		}
		return Host{}, fmt.Errorf("updating host facts: %w", err)
	}
	return hostFromRow(row), nil
}

func snapshotFromRow(r storedb.HardwareSnapshot) Snapshot {
	return Snapshot{
		ID:            fromPgUUID(r.ID),
		HostID:        fromPgUUID(r.HostID),
		TakenAt:       fromPgTimestamptz(r.TakenAt),
		SchemaVersion: int(r.SchemaVersion),
		Manifest:      json.RawMessage(r.Manifest),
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

// fromPgInt32Ptr/toPgInt32Ptr convert between the domain's *int and sqlc's
// *int32 for nullable int columns (cpu_cores, disk_count, nic_count,
// gpu_count) — plain int is friendlier to callers than a Postgres-width type.
func fromPgInt32Ptr(p *int32) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

func toPgInt32Ptr(p *int) *int32 {
	if p == nil {
		return nil
	}
	v := int32(*p)
	return &v
}
