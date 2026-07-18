package main

// The manifest types below are the in-guest half of the Phase 2 inspection
// contract (docs/notes/inspection-contract.md — BINDING). Field names and
// JSON shape must match that document exactly; the server decodes this
// independently. Keep this file in sync with the contract, not the other way
// around.

// SchemaVersion is the only manifest schema this agent emits. The server
// rejects anything else with 400.
const SchemaVersion = 1

// Manifest is the top-level body POSTed to {server}/api/v1/inspections.
type Manifest struct {
	SchemaVersion int    `json:"schema_version"`
	SystemUUID    string `json:"system_uuid"`
	CollectedAt   string `json:"collected_at"` // RFC3339
	Facts         Facts  `json:"facts"`
}

// Facts is the collected hardware inventory.
type Facts struct {
	System  SystemFacts `json:"system"`
	CPU     CPUFacts    `json:"cpu"`
	Memory  MemoryFacts `json:"memory"`
	Disks   []Disk      `json:"disks"`
	NICs    []NIC       `json:"nics"`
	PCIGPUs []PCIGPU    `json:"pci_gpus,omitempty"` // omit when none
}

// SystemFacts mirrors Redfish/DMTF system identity terms.
type SystemFacts struct {
	Manufacturer string `json:"manufacturer"`
	Product      string `json:"product"`
	Serial       string `json:"serial"`
}

// CPUFacts summarizes processor topology.
type CPUFacts struct {
	Arch    string `json:"arch"`
	Model   string `json:"model"`
	Sockets int    `json:"sockets"`
	Cores   int    `json:"cores"`
	Threads int    `json:"threads"`
}

// MemoryFacts is total installed physical memory.
type MemoryFacts struct {
	TotalBytes int64 `json:"total_bytes"`
}

// Disk is one block device. SmartOK is a pointer so it serializes as JSON
// null when SMART is unavailable (e.g. virtio), per the contract.
type Disk struct {
	Name       string `json:"name"`
	Model      string `json:"model"`
	Serial     string `json:"serial"`
	SizeBytes  int64  `json:"size_bytes"`
	Rotational bool   `json:"rotational"`
	SmartOK    *bool  `json:"smart_ok"`
}

// NIC is one network interface. LLDP is omitted when no neighbor was heard.
type NIC struct {
	Name string `json:"name"`
	MAC  string `json:"mac"`
	LLDP *LLDP  `json:"lldp,omitempty"`
}

// LLDP carries the switch-side truth for a NIC when a neighbor frame was
// captured. (This spike omits LLDP capture — see collect.go.)
type LLDP struct {
	Chassis string `json:"chassis"`
	Port    string `json:"port"`
}

// PCIGPU identifies a GPU by PCI IDs (ghw path — no driver required).
type PCIGPU struct {
	VendorID    string `json:"vendor_id"`
	DeviceID    string `json:"device_id"`
	Description string `json:"description"`
}
