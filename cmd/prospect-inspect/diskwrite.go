package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

// blockDevice is a candidate provisioning target enumerated from /sys/block.
type blockDevice struct {
	Name      string // e.g. "sda"
	Path      string // e.g. "/dev/sda"
	SizeBytes int64
	Removable bool
	ReadOnly  bool
}

// selectTargetDisk picks the provisioning target: the largest non-removable,
// writable, whole block device. Deterministic — candidates are logged and ties
// broken by name — so the same hardware always images the same disk, which is
// the contract's promise (docs/notes/provisioning-contract.md). Optical media
// (the boot ISO, sr*), loop/ram/zram pseudo-devices and removable media are
// excluded.
func selectTargetDisk(logf func(string, ...any)) (blockDevice, error) {
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return blockDevice{}, fmt.Errorf("read /sys/block: %w", err)
	}

	var candidates []blockDevice
	for _, e := range entries {
		name := e.Name()
		if isPseudoBlockName(name) {
			continue
		}
		dev := blockDevice{Name: name, Path: "/dev/" + name}
		dev.SizeBytes = readSectorsBytes("/sys/block/" + name + "/size")
		dev.Removable = readSysFlag("/sys/block/" + name + "/removable")
		dev.ReadOnly = readSysFlag("/sys/block/" + name + "/ro")
		logf("disk: candidate %s size=%dB removable=%v ro=%v", dev.Path, dev.SizeBytes, dev.Removable, dev.ReadOnly)

		if dev.SizeBytes <= 0 || dev.Removable || dev.ReadOnly {
			continue
		}
		candidates = append(candidates, dev)
	}
	if len(candidates) == 0 {
		return blockDevice{}, fmt.Errorf("no suitable non-removable target disk found")
	}

	// Largest first; ties broken by name for determinism.
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].SizeBytes != candidates[j].SizeBytes {
			return candidates[i].SizeBytes > candidates[j].SizeBytes
		}
		return candidates[i].Name < candidates[j].Name
	})
	chosen := candidates[0]
	logf("disk: selected %s (%dB) as provisioning target", chosen.Path, chosen.SizeBytes)
	return chosen, nil
}

// isPseudoBlockName filters out block-device names that are never provisioning
// targets: optical (the boot ISO), loop, ram and zram devices.
func isPseudoBlockName(name string) bool {
	for _, p := range []string{"sr", "loop", "ram", "zram", "fd", "dm-", "md"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func readSectorsBytes(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	sectors, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0
	}
	return sectors * 512 // /sys reports size in 512-byte sectors regardless of LBS
}

func readSysFlag(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(b)) == "1"
}

// streamImageToDisk downloads the zstd-compressed image at url, decompresses it,
// and writes the decompressed bytes straight to devPath while computing their
// SHA-256. It returns the number of bytes written and the hex digest of the
// *decompressed* image — which the caller verifies against
// prospect.image_sha256 (docs/notes/provisioning-contract.md). No temp file: the
// stream is decompressed and written in one pass.
func streamImageToDisk(ctx context.Context, url, devPath string, logf func(string, ...any)) (int64, string, error) {
	logf("image: GET %s", url)
	resp, err := httpGetWithRetry(ctx, url, logf)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()

	dec, err := zstd.NewReader(resp.Body)
	if err != nil {
		return 0, "", fmt.Errorf("init zstd decoder: %w", err)
	}
	defer dec.Close()

	out, err := os.OpenFile(devPath, os.O_WRONLY, 0)
	if err != nil {
		return 0, "", fmt.Errorf("open target %s: %w", devPath, err)
	}
	defer func() { _ = out.Close() }()

	h := sha256.New()
	tee := io.TeeReader(dec, h) // hash the decompressed bytes as they stream
	buf := make([]byte, 4<<20)  // 4 MiB copy buffer
	written, err := io.CopyBuffer(out, tee, buf)
	if err != nil {
		return written, "", fmt.Errorf("write image to %s after %d bytes: %w", devPath, written, err)
	}
	if err := out.Sync(); err != nil {
		return written, "", fmt.Errorf("sync %s: %w", devPath, err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	logf("image: wrote %d decompressed bytes to %s, sha256=%s", written, devPath, sum)
	return written, sum, nil
}

// httpGetWithRetry issues a GET, retrying transient failures (connection
// refused while the agent's image server warms up, 5xx) for up to ~60s. A 4xx
// is terminal.
func httpGetWithRetry(ctx context.Context, url string, logf func(string, ...any)) (*http.Response, error) {
	client := &http.Client{Timeout: 0} // no overall timeout: large image body
	deadline := time.Now().Add(60 * time.Second)
	backoff := time.Second
	attempt := 0
	for {
		attempt++
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		switch {
		case err != nil:
			logf("image: GET attempt %d: %v", attempt, err)
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return resp, nil
		case resp.StatusCode >= 400 && resp.StatusCode < 500:
			_ = resp.Body.Close()
			return nil, fmt.Errorf("image server returned %d for %s", resp.StatusCode, url)
		default:
			logf("image: GET attempt %d: server %d", attempt, resp.StatusCode)
			_ = resp.Body.Close()
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("image GET failed after %d attempt(s)", attempt)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 8*time.Second {
			backoff *= 2
		}
	}
}

// rereadPartitionTable asks the kernel to re-scan devPath's partition table via
// the BLKRRPART ioctl, so the partitions written to the raw device (the image's
// own + the appended CIDATA) appear as /dev/<dev>N nodes. Best-effort: the agent
// itself operates on the whole-disk device, but a consistent kernel view is
// good hygiene and matches the contract.
func rereadPartitionTable(devPath string, logf func(string, ...any)) {
	f, err := os.OpenFile(devPath, os.O_RDONLY, 0)
	if err != nil {
		logf("partprobe: open %s: %v", devPath, err)
		return
	}
	defer func() { _ = f.Close() }()
	if err := unix.IoctlSetInt(int(f.Fd()), unix.BLKRRPART, 0); err != nil {
		logf("partprobe: BLKRRPART %s: %v (continuing)", devPath, err)
		return
	}
	logf("partprobe: kernel re-read partition table on %s", devPath)
}
