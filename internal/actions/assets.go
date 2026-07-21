package actions

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync"
)

// assetRegistry serves per-action boot assets (the built inspection or
// provisioning ISO, and the NoCloud seed tar) over HTTP for exactly as long
// as the owning action is executing. Assets are addressed as
//
//	GET /boot/{secret}/boot.iso
//	GET /boot/{secret}/seed.tar
//
// where {secret} is a high-entropy per-action value:
//
//   - the ISO is fetched by the BMC/emulator (sushy downloads it into its
//     storage pool on InsertVirtualMedia);
//   - the seed tar is fetched from inside the guest by the ramdisk agent
//     (prospect.seed on the kernel cmdline). For provision actions the
//     secret IS the per-action boot token, so possession of the token is
//     what authorizes the fetch — the ramdisk agent sends the token only on
//     POSTs (contract), so a header check is not available for these GETs.
//
// This is the interim stand-in for docs/02-architecture.md §6's "boot assets
// served with short-lived signed URLs": unguessable, single-purpose,
// unregistered the moment the action finishes.
type assetRegistry struct {
	mu     sync.RWMutex
	assets map[string]assetEntry // secret -> files
}

type assetEntry struct {
	isoPath  string
	seedPath string // "" when the action has no seed
}

func newAssetRegistry() *assetRegistry {
	return &assetRegistry{assets: map[string]assetEntry{}}
}

// register makes the given files fetchable under secret.
func (r *assetRegistry) register(secret, isoPath, seedPath string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.assets[secret] = assetEntry{isoPath: isoPath, seedPath: seedPath}
}

// unregister removes the secret; subsequent fetches 404.
func (r *assetRegistry) unregister(secret string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.assets, secret)
}

// Handler serves the registry. Mount it at /boot/ on the main listener,
// outside the OIDC chokepoint (BMCs and ramdisks have no user identity).
func (r *assetRegistry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// Expected path shape (after the /boot mount prefix is stripped by
		// chi): /{secret}/{file}.
		parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
		if len(parts) != 2 {
			http.NotFound(w, req)
			return
		}
		secret, file := parts[0], parts[1]

		r.mu.RLock()
		entry, ok := r.assets[secret]
		r.mu.RUnlock()
		if !ok {
			http.NotFound(w, req)
			return
		}

		var path string
		switch file {
		case "boot.iso":
			path = entry.isoPath
		case "seed.tar":
			path = entry.seedPath
		}
		if path == "" {
			http.NotFound(w, req)
			return
		}
		// http.ServeFile handles range requests (sushy and libvirt use them
		// for large ISOs) and content-length for free.
		http.ServeFile(w, req, filepath.Clean(path))
	})
}
