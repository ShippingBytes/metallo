// Package registry implements agent-side OCI artifact handling: pulling OS
// images, the inspection/provisioning ramdisk, and custom action images by
// digest from the org's registry (ORAS artifacts), the content-addressed
// pull-through cache so concurrently-imaging hosts pull from the rack-local
// agent rather than across the WAN, and sigstore/cosign verify-only
// signature checks.
//
// See docs/02-architecture.md §4b (Artifact distribution: OCI everywhere)
// and docs/04-build-vs-reuse.md §4 (OCI pull/push via oras-go +
// go-containerregistry, cosign verify-only, zot as the documented
// site-local mirror option).
package registry
