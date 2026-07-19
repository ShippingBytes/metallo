package main

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// The types in this file mirror the JSON wire shapes served by prospectd's
// REST API (internal/api/hosts.go, scans.go, inspections.go, handlers.go,
// and the underlying internal/store.Host/Scan/Snapshot types they encode).
// prospectctl is a standalone HTTP client — it does not import internal/api
// or internal/store — so these are kept in sync with the API contract by
// hand rather than by sharing Go types with the server.

// Host is the JSON shape of a hosts row, as returned by GET /api/v1/hosts
// and GET /api/v1/hosts/{id}.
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

	// Summary facts denormalized from the latest hardware snapshot; unset
	// until the host has been inspected at least once.
	CPUArch     *string    `json:"cpu_arch"`
	CPUModel    *string    `json:"cpu_model"`
	CPUCores    *int       `json:"cpu_cores"`
	MemoryBytes *int64     `json:"memory_bytes"`
	DiskCount   *int       `json:"disk_count"`
	NICCount    *int       `json:"nic_count"`
	GPUCount    *int       `json:"gpu_count"`
	InspectedAt *time.Time `json:"inspected_at,omitempty"`
}

// Snapshot is the JSON shape of a hardware_snapshots row, as returned by
// GET /api/v1/hosts/{id}/snapshots.
type Snapshot struct {
	ID            uuid.UUID       `json:"id"`
	HostID        uuid.UUID       `json:"host_id"`
	TakenAt       time.Time       `json:"taken_at"`
	SchemaVersion int             `json:"schema_version"`
	Manifest      json.RawMessage `json:"manifest"`
}

// Scan is the JSON shape of a scans row, as returned by GET /api/v1/scans,
// GET /api/v1/scans/{id}, and POST /api/v1/scans.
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

// scanTerminal reports whether s.Status is a terminal state `scans start
// --wait` should stop polling at. prospectd's scan runner only ever
// transitions a scan out of "running" once, into "succeeded" or "failed"
// (internal/api.StartScan / the ScanRunner it calls) — but a CLI polling
// loop should treat any status other than "running" as terminal so it
// doesn't spin forever against a future/unknown status value.
func (s Scan) scanTerminal() bool {
	return s.Status != "running"
}

// Credential is a BMC credential candidate submitted with `scans start`.
// It is marshaled into the request body only — never logged or echoed
// back by any command in this package.
type Credential struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// createScanRequest is the body of POST /api/v1/scans.
type createScanRequest struct {
	Targets     []string     `json:"targets"`
	Credentials []Credential `json:"credentials"`
}

// errorResponse is the body shape of every non-2xx prospectd JSON response.
type errorResponse struct {
	Error string `json:"error"`
}

// HealthzResponse is the body of GET /healthz.
type HealthzResponse struct {
	Status  string `json:"status"`
	Mode    string `json:"mode"`
	Version string `json:"version"`
}

// VersionResponse is the body of GET /version.
type VersionResponse struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Mode    string `json:"mode"`
}
