package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// hostStore is the subset of *store.Store inventory needs, so tests can
// substitute a fake without touching Postgres.
type hostStore interface {
	UpsertHost(ctx context.Context, p store.UpsertHostParams) (store.Host, error)
	FinishScan(ctx context.Context, p store.FinishScanParams) (store.Scan, error)
	FindHostBySystemID(ctx context.Context, systemID string) (store.Host, error)
	InsertSnapshot(ctx context.Context, p store.InsertSnapshotParams) (store.Snapshot, error)
	UpdateHostFacts(ctx context.Context, p store.UpdateHostFactsParams) (store.Host, error)
	UpdateHostLabels(ctx context.Context, id uuid.UUID, labels map[string]string) (store.Host, error)
}

// Service is the thin layer over store that turns a scan's raw findings
// into Host rows and a finished Scan row. It intentionally does not import
// internal/discovery (see docs/02-architecture.md §2/§3): discovery adapts
// its own results into the neutral ScanResult shape defined here, keeping
// the dependency arrow one-directional.
type Service struct {
	store hostStore
}

// New builds a Service over the given store.
func New(st hostStore) *Service {
	return &Service{store: st}
}

// SystemResult is one Redfish System found at an endpoint during a scan —
// vendor-neutral facts as reported, not yet interpreted.
type SystemResult struct {
	// SystemID is the Redfish System's Id (or equivalent stable identifier),
	// used together with Endpoint as the host's natural key.
	SystemID    string
	Vendor      string
	Model       string
	Serial      string
	PowerState  string
	Health      string
	BMCFirmware string
	// Raw is the full raw Redfish System document (or as much of it as the
	// caller wants preserved), stored verbatim in hosts.raw.
	Raw json.RawMessage
}

// EndpointResult is everything discovered at one BMC endpoint: its Redfish
// ServiceRoot version and every System found underneath it (BMCs may expose
// more than one System, e.g. blade chassis).
type EndpointResult struct {
	Endpoint       string
	RedfishVersion string
	Systems        []SystemResult
}

// ScanResults is the full neutral result set for one scan run.
type ScanResults []EndpointResult

// RecordScanResults upserts a Host row for every System found across
// results, then marks the scan finished with status "completed" and the
// resulting endpoint/system counts. It is the only write path from a scan
// run into the hosts table.
func (s *Service) RecordScanResults(ctx context.Context, scanID uuid.UUID, results ScanResults) error {
	systemCount := 0
	for _, ep := range results {
		for _, sys := range ep.Systems {
			p := store.UpsertHostParams{
				Endpoint:       ep.Endpoint,
				SystemID:       sys.SystemID,
				RedfishVersion: strPtr(ep.RedfishVersion),
				Vendor:         strPtr(sys.Vendor),
				Model:          strPtr(sys.Model),
				Serial:         strPtr(sys.Serial),
				PowerState:     strPtr(sys.PowerState),
				Health:         strPtr(sys.Health),
				BMCFirmware:    strPtr(sys.BMCFirmware),
				Raw:            sys.Raw,
			}
			if _, err := s.store.UpsertHost(ctx, p); err != nil {
				return fmt.Errorf("recording host %s/%s: %w", ep.Endpoint, sys.SystemID, err)
			}
			systemCount++
		}
	}

	if _, err := s.store.FinishScan(ctx, store.FinishScanParams{
		ID:             scanID,
		Status:         "completed",
		FoundEndpoints: len(results),
		FoundSystems:   systemCount,
	}); err != nil {
		return fmt.Errorf("finishing scan %s: %w", scanID, err)
	}
	return nil
}

// RecordScanFailure marks a scan as failed with the given error, e.g. when
// the ScanRunner errors before (or instead of) producing any results.
func (s *Service) RecordScanFailure(ctx context.Context, scanID uuid.UUID, scanErr error) error {
	msg := scanErr.Error()
	if _, err := s.store.FinishScan(ctx, store.FinishScanParams{
		ID:     scanID,
		Status: "failed",
		Error:  &msg,
	}); err != nil {
		return fmt.Errorf("recording scan %s failure: %w", scanID, err)
	}
	return nil
}

// strPtr returns nil for an empty string, otherwise a pointer to it — empty
// Redfish fields become SQL NULL rather than empty-string noise.
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// --- Phase 2 inspection: manifest ingestion ---
//
// Manifest is the neutral, JSON-tagged shape of the ramdisk agent's
// inspection payload — the binding contract in
// docs/notes/inspection-contract.md. Field naming and nesting match that
// document exactly; changes to either must happen together.

// SupportedSchemaVersion is the only manifest schema_version this build
// accepts. A mismatch is a 400 at the API layer, not a store/inventory
// concern (docs/notes/inspection-contract.md: "400 malformed / wrong
// schema_version").
const SupportedSchemaVersion = 1

// Manifest is the top-level inspection payload POSTed to
// /api/v1/inspections.
type Manifest struct {
	SchemaVersion int       `json:"schema_version"`
	SystemUUID    string    `json:"system_uuid"`
	CollectedAt   time.Time `json:"collected_at"`
	Facts         Facts     `json:"facts"`
}

// Facts is the full set of hardware facts collected by the ramdisk agent.
type Facts struct {
	System  SystemFacts `json:"system"`
	CPU     CPUFacts    `json:"cpu"`
	Memory  MemoryFacts `json:"memory"`
	Disks   []DiskFacts `json:"disks"`
	NICs    []NICFacts  `json:"nics"`
	PCIGPUs []GPUFacts  `json:"pci_gpus,omitempty"`
}

// SystemFacts mirrors DMTF/Redfish system identity terms
// (docs/04-build-vs-reuse.md §3).
type SystemFacts struct {
	Manufacturer string `json:"manufacturer"`
	Product      string `json:"product"`
	Serial       string `json:"serial"`
}

// CPUFacts describes the host's processor(s).
type CPUFacts struct {
	Arch    string `json:"arch"`
	Model   string `json:"model"`
	Sockets int    `json:"sockets"`
	Cores   int    `json:"cores"`
	Threads int    `json:"threads"`
}

// MemoryFacts describes installed RAM.
type MemoryFacts struct {
	TotalBytes int64 `json:"total_bytes"`
}

// DiskFacts describes one block device. SMARTOK is nil when SMART is
// unavailable (e.g. virtio), never false-by-default.
type DiskFacts struct {
	Name       string `json:"name"`
	Model      string `json:"model"`
	Serial     string `json:"serial"`
	SizeBytes  int64  `json:"size_bytes"`
	Rotational bool   `json:"rotational"`
	SMARTOK    *bool  `json:"smart_ok"`
}

// NICFacts describes one network interface. LLDP is omitted entirely when
// no neighbor was heard, per the contract.
type NICFacts struct {
	Name string     `json:"name"`
	MAC  string     `json:"mac"`
	LLDP *LLDPFacts `json:"lldp,omitempty"`
}

// LLDPFacts is the LLDP neighbor heard on a NIC — rack/switch-port truth.
type LLDPFacts struct {
	Chassis string `json:"chassis"`
	Port    string `json:"port"`
}

// GPUFacts describes one PCI GPU device.
type GPUFacts struct {
	VendorID    string `json:"vendor_id"`
	DeviceID    string `json:"device_id"`
	Description string `json:"description"`
}

// ErrUnknownSystem is returned by RecordInspection when the manifest's
// system_uuid matches no known host (docs/notes/inspection-contract.md:
// "404 unknown system_uuid — manifest from a host we've never discovered;
// not stored").
var ErrUnknownSystem = errors.New("inventory: unknown system_uuid")

// RecordInspection implements the write path of
// docs/notes/inspection-contract.md: match the manifest's system_uuid
// (case-insensitively) against a known host, store the manifest as a new
// versioned hardware_snapshots row, denormalize the summary facts onto the
// host row, and transition host state to "inspected" — from any prior
// state, since re-inspection is allowed and must not be blocked by e.g. an
// `available` or `provisioned` host being re-run through the ramdisk.
// last_seen is left untouched; only discovery updates it.
//
// Returns ErrUnknownSystem (wrap-checkable via errors.Is) when no host's
// system_id matches, so callers (internal/api) can map it to 404 without
// inspecting the error string.
func (s *Service) RecordInspection(ctx context.Context, m Manifest) (store.Snapshot, error) {
	host, err := s.store.FindHostBySystemID(ctx, m.SystemUUID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Snapshot{}, ErrUnknownSystem
		}
		return store.Snapshot{}, fmt.Errorf("finding host by system_uuid %q: %w", m.SystemUUID, err)
	}

	manifestJSON, err := json.Marshal(m)
	if err != nil {
		return store.Snapshot{}, fmt.Errorf("marshaling manifest: %w", err)
	}

	snap, err := s.store.InsertSnapshot(ctx, store.InsertSnapshotParams{
		HostID:        host.ID,
		SchemaVersion: m.SchemaVersion,
		Manifest:      manifestJSON,
	})
	if err != nil {
		return store.Snapshot{}, fmt.Errorf("inserting snapshot for host %s: %w", host.ID, err)
	}

	cpuArch := strPtr(m.Facts.CPU.Arch)
	cpuModel := strPtr(m.Facts.CPU.Model)
	cpuCores := m.Facts.CPU.Cores
	memBytes := m.Facts.Memory.TotalBytes
	diskCount := len(m.Facts.Disks)
	nicCount := len(m.Facts.NICs)
	gpuCount := len(m.Facts.PCIGPUs)

	if _, err := s.store.UpdateHostFacts(ctx, store.UpdateHostFactsParams{
		ID:          host.ID,
		CPUArch:     cpuArch,
		CPUModel:    cpuModel,
		CPUCores:    &cpuCores,
		MemoryBytes: &memBytes,
		DiskCount:   &diskCount,
		NICCount:    &nicCount,
		GPUCount:    &gpuCount,
	}); err != nil {
		return store.Snapshot{}, fmt.Errorf("denormalizing facts onto host %s: %w", host.ID, err)
	}

	if _, err := s.store.UpdateHostLabels(ctx, host.ID, MergeLabels(host.Labels, DeriveAutoLabels(m.Facts))); err != nil {
		return store.Snapshot{}, fmt.Errorf("deriving labels onto host %s: %w", host.ID, err)
	}

	return snap, nil
}

// --- Label auto-derivation (docs/02-architecture.md §2: "a few
// auto-derived from facts (vendor, arch, ...)") ---

// AutoLabelKeys are the reserved, system-owned label keys. They are
// (re)computed from facts on every inspection and always overwrite whatever
// value the key held before — including a user-set value. User labels live
// under any *other* key and are preserved verbatim across re-inspections;
// the API layer rejects writes to reserved keys so the split stays clean
// (auto keys are owned by the system, user keys by operators — separate,
// reserved namespaces rather than a precedence fight).
var AutoLabelKeys = []string{"vendor", "arch", "model"}

// DeriveAutoLabels computes the system-owned labels from a manifest's facts:
//
//	vendor — lower(system.manufacturer)
//	arch   — cpu.arch (as reported, e.g. "amd64")
//	model  — system.product
//
// Keys whose source fact is empty are omitted (never an empty-string label).
func DeriveAutoLabels(f Facts) map[string]string {
	auto := map[string]string{}
	if v := strings.TrimSpace(f.System.Manufacturer); v != "" {
		auto["vendor"] = strings.ToLower(v)
	}
	if v := strings.TrimSpace(f.CPU.Arch); v != "" {
		auto["arch"] = v
	}
	if v := strings.TrimSpace(f.System.Product); v != "" {
		auto["model"] = v
	}
	return auto
}

// MergeLabels overlays the freshly derived auto labels onto a host's
// existing labels: user keys are preserved, reserved keys are replaced (and
// removed when the new derivation no longer produces them, so stale facts
// don't linger). The inputs are not mutated.
func MergeLabels(existing, auto map[string]string) map[string]string {
	out := make(map[string]string, len(existing)+len(auto))
	for k, v := range existing {
		out[k] = v
	}
	for _, k := range AutoLabelKeys {
		delete(out, k)
	}
	for k, v := range auto {
		out[k] = v
	}
	return out
}

// IsAutoLabelKey reports whether key is one of the reserved system-owned
// label keys — the API uses it to reject user writes to them.
func IsAutoLabelKey(key string) bool {
	return slices.Contains(AutoLabelKeys, key)
}
