package bmc

// System is one ComputerSystem enumerated behind a Redfish endpoint. A real
// BMC exposes exactly one; a Redfish aggregator (or the sushy-tools lab)
// exposes many behind a single service root — hence the endpoint→[]System
// data model (see docs/02-architecture.md §3).
type System struct {
	// ID is the Redfish ComputerSystem Id (stable within the endpoint).
	ID string `json:"id"`
	// UUID is the SMBIOS system UUID when the BMC reports it — the
	// preferred reconciliation key across re-scans (docs/02 §3).
	UUID string `json:"uuid,omitempty"`
	// Vendor is the system Manufacturer (falls back to Chassis).
	Vendor string `json:"vendor,omitempty"`
	// Model is the system Model (falls back to Chassis Model).
	Model string `json:"model,omitempty"`
	// Serial is the system SerialNumber (falls back to Chassis).
	Serial string `json:"serial,omitempty"`
	// PowerState is the Redfish PowerState (On/Off/...).
	PowerState string `json:"power_state,omitempty"`
	// Health is Status.Health (OK/Warning/Critical).
	Health string `json:"health,omitempty"`
	// BMCFirmware is the FirmwareVersion of a managing Manager (BMC).
	BMCFirmware string `json:"bmc_fw,omitempty"`
}

// ServiceRoot is the result of an unauthenticated GET /redfish/v1 probe.
type ServiceRoot struct {
	// RedfishVersion is the advertised protocol version; its presence is
	// how we positively identify a Redfish endpoint.
	RedfishVersion string `json:"redfish_version"`
	// UUID is the service root UUID (identifies the BMC/aggregator itself).
	UUID string `json:"uuid,omitempty"`
	// Vendor is the service Vendor/OEM string when advertised.
	Vendor string `json:"vendor,omitempty"`
}
