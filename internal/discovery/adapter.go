package discovery

import (
	"encoding/json"

	"github.com/shippingbytes/metallo/internal/inventory"
)

// ToScanResults converts a discovery Result into the neutral
// inventory.ScanResults shape. The dependency arrow points discovery ->
// inventory (never the reverse), which is what keeps inventory free of any
// Redfish/discovery knowledge: discovery owns the translation from its own
// endpoint/System types into the vendor-neutral facts inventory persists
// (see docs/02-architecture.md §2/§3 and internal/inventory's package doc).
//
// The host natural key is (endpoint, system_id); we canonicalize the
// endpoint as scheme://addr so re-scans of the same BMC upsert rather than
// duplicate.
func ToScanResults(res *Result) inventory.ScanResults {
	if res == nil {
		return nil
	}
	out := make(inventory.ScanResults, 0, len(res.Endpoints))
	for _, ep := range res.Endpoints {
		er := inventory.EndpointResult{
			Endpoint:       ep.Scheme + "://" + ep.Addr,
			RedfishVersion: ep.RedfishVersion,
			Systems:        make([]inventory.SystemResult, 0, len(ep.Systems)),
		}
		for _, s := range ep.Systems {
			// Preserve the enumerated System verbatim in hosts.raw. Marshal
			// cannot fail for this plain struct; ignore the error rather than
			// drop the whole record over it.
			raw, _ := json.Marshal(s)
			er.Systems = append(er.Systems, inventory.SystemResult{
				SystemID:    s.ID,
				Vendor:      s.Vendor,
				Model:       s.Model,
				Serial:      s.Serial,
				PowerState:  s.PowerState,
				Health:      s.Health,
				BMCFirmware: s.BMCFirmware,
				Raw:         json.RawMessage(raw),
			})
		}
		out = append(out, er)
	}
	return out
}
