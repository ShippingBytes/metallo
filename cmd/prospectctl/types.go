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

// actionTerminal reports whether a.Status is terminal for `hosts inspect
// --wait`. The engine transitions an action queued -> running -> succeeded
// | failed (internal/store/provisioning.go); any non-terminal future status
// is still treated as "keep waiting" by only stopping on the two known
// terminals, so an unknown value doesn't make the poll loop exit early with
// a misleading success.
func (a Action) actionTerminal() bool {
	return a.Status == "succeeded" || a.Status == "failed"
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

// Profile is the JSON shape of a host_profiles row, as returned by
// GET /api/v1/profiles and GET /api/v1/profiles/{id} (and the body of
// POST/PUT). It mirrors store.Profile.
type Profile struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	ImageURL     string    `json:"image_url"`
	ImageSHA256  string    `json:"image_sha256"`
	SeedUserData string    `json:"seed_user_data,omitempty"`
	Description  string    `json:"description,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// createProfileRequest is the body of POST /api/v1/profiles.
type createProfileRequest struct {
	Name         string `json:"name"`
	ImageURL     string `json:"image_url"`
	ImageSHA256  string `json:"image_sha256"`
	SeedUserData string `json:"seed_user_data"`
	Description  string `json:"description"`
}

// Rule is the JSON shape of a placement_rules row, as returned by
// GET /api/v1/rules and GET /api/v1/rules/{id} (and the body of
// POST/PUT). It mirrors store.Rule.
type Rule struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Priority  int       `json:"priority"`
	Selector  string    `json:"selector"`
	ProfileID uuid.UUID `json:"profile_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// createRuleRequest is the body of POST /api/v1/rules. ProfileID is a
// UUID string, parsed by the server into uuid.UUID.
type createRuleRequest struct {
	Name      string `json:"name"`
	Priority  int    `json:"priority"`
	Selector  string `json:"selector"`
	ProfileID string `json:"profile_id"`
}

// ActionStep is one entry of an action's append-only step log.
type ActionStep struct {
	At     time.Time `json:"at"`
	Step   string    `json:"step"`
	Detail string    `json:"detail,omitempty"`
}

// Action is the JSON shape of an actions row, as returned by
// GET /api/v1/actions, GET /api/v1/actions/{id}, and
// GET /api/v1/hosts/{id}/actions. It mirrors store.Action.
type Action struct {
	ID         uuid.UUID    `json:"id"`
	HostID     uuid.UUID    `json:"host_id"`
	Type       string       `json:"type"`
	Status     string       `json:"status"`
	Steps      []ActionStep `json:"steps"`
	Error      *string      `json:"error,omitempty"`
	CreatedBy  string       `json:"created_by"`
	CreatedAt  time.Time    `json:"created_at"`
	StartedAt  *time.Time   `json:"started_at,omitempty"`
	FinishedAt *time.Time   `json:"finished_at,omitempty"`
}

// DryRunHost is one host's row in a dry-run bucket (internal/actions.DryRunHost).
type DryRunHost struct {
	HostID         string `json:"host_id"`
	CurrentProfile string `json:"current_profile_id,omitempty"`
	NewProfile     string `json:"new_profile_id,omitempty"`
	Rule           string `json:"rule,omitempty"`
}

// DryRunResult is the response of POST /api/v1/rules/dry-run
// (internal/actions.DryRunResult): the fleet-wide diff of what the stored
// rule set would assign/change/clear against current desired-profile slots.
type DryRunResult struct {
	Counts      map[string]int `json:"counts"`
	WouldAssign []DryRunHost   `json:"would_assign"`
	WouldChange []DryRunHost   `json:"would_change"`
	WouldClear  []DryRunHost   `json:"would_clear"`
	Ambiguous   []DryRunHost   `json:"ambiguous"`
	Skipped     int            `json:"skipped_no_facts"`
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
