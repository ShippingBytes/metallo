package main

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/partition/gpt"
	"golang.org/x/sys/unix"
)

// Provision mode: the same ramdisk binary, booted with prospect.mode=provision,
// writes a zstd-compressed raw OS image to the target disk, verifies its
// SHA-256, appends a NoCloud CIDATA seed partition, reports progress, and
// reboots into the freshly imaged disk. The full contract, including the
// status-report JSON and failure semantics, is
// docs/notes/provisioning-contract.md — keep this file in sync with it.

// seedPartitionSizeMiB is the size of the appended CIDATA partition. Generous
// for two small YAML files, tiny next to any disk we would provision.
const seedPartitionSizeMiB = 16

// provisionConfig is everything provision mode reads from the kernel cmdline
// (docs/notes/provisioning-contract.md).
type provisionConfig struct {
	server      string // prospect.server (base for relative URLs)
	token       string // prospect.token
	imageURL    string // prospect.image (absolute or path)
	imageSHA256 string // prospect.image_sha256 (hex of UNcompressed image)
	seedURL     string // prospect.seed (optional; absolute or path)
	reportURL   string // prospect.report (absolute or path)
	rebootDelay time.Duration
}

func loadProvisionConfig(server, token string) provisionConfig {
	cfg := provisionConfig{
		server:      server,
		token:       token,
		imageURL:    resolveURL(cmdlineValue("prospect.image"), server),
		imageSHA256: strings.ToLower(cmdlineValue("prospect.image_sha256")),
		seedURL:     resolveURL(cmdlineValue("prospect.seed"), server),
		reportURL:   resolveURL(cmdlineValue("prospect.report"), server),
		rebootDelay: 3 * time.Second,
	}
	if v := cmdlineValue("prospect.reboot_delay"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
			cfg.rebootDelay = time.Duration(secs) * time.Second
		}
	}
	return cfg
}

// resolveURL resolves a contract URL value: absolute http(s) URLs pass
// through; a path (leading /) resolves against the server base; empty stays
// empty.
func resolveURL(v, server string) string {
	switch {
	case v == "":
		return ""
	case strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://"):
		return v
	case server == "":
		return "" // a relative URL without a server base is unusable
	default:
		return strings.TrimRight(server, "/") + "/" + strings.TrimLeft(v, "/")
	}
}

// runProvision executes the provisioning flow as PID 1. It returns
// (rather than powering off/rebooting itself) only in dev mode; as init the
// terminal states are: success -> reboot into the imaged disk, failure ->
// report + return (caller powers off). isInit gates the actual reboot so the
// flow is dry-runnable on a dev host.
func runProvision(cfg provisionConfig, isInit bool, logf func(string, ...any)) {
	rep := newReporter(cfg.reportURL, cfg.token, readProductUUID(logf), logf)

	fail := func(step, msg string, err error) {
		logf("provision: FAILED at %s: %v", step, err)
		rep.post(phaseFailure, step, msg, err.Error())
	}

	if cfg.imageURL == "" {
		fail("select-disk", "no image configured", fmt.Errorf("prospect.image missing from kernel cmdline"))
		return
	}
	if len(cfg.imageSHA256) != 64 {
		fail("select-disk", "bad image digest", fmt.Errorf("prospect.image_sha256 %q is not a hex sha256", cfg.imageSHA256))
		return
	}

	rep.post(phaseStart, "", "provisioning started", "")

	// --- 1. target disk ------------------------------------------------------
	target, err := selectTargetDisk(logf)
	if err != nil {
		fail("select-disk", "no provisioning target", err)
		return
	}
	rep.targetDisk = target.Path
	rep.post(phaseStep, "select-disk", fmt.Sprintf("selected %s (%d bytes)", target.Path, target.SizeBytes), "")

	// --- 2. stream image -> disk, hashing decompressed bytes ----------------
	ctx := context.Background()
	written, sum, err := streamImageToDisk(ctx, cfg.imageURL, target.Path, logf)
	rep.bytesWritten = written
	if err != nil {
		fail("write-image", "image write failed", err)
		return
	}
	rep.post(phaseStep, "write-image", fmt.Sprintf("wrote %d decompressed bytes", written), "")

	// --- 3. verify sha256 of the decompressed image --------------------------
	if !strings.EqualFold(sum, cfg.imageSHA256) {
		fail("verify-sha256", "image digest mismatch",
			fmt.Errorf("got %s, want %s (disk contents are scrap)", sum, cfg.imageSHA256))
		return
	}
	rep.imageSHA256 = sum
	logf("provision: sha256 verified: %s", sum)
	rep.post(phaseStep, "verify-sha256", "decompressed image digest verified", "")

	// --- 4. kernel re-reads the partition table ------------------------------
	rereadPartitionTable(target.Path, logf)
	rep.post(phaseStep, "partprobe", "partition table re-read (BLKRRPART)", "")

	// --- 5. NoCloud seed partition -------------------------------------------
	if cfg.seedURL != "" {
		files, err := fetchSeedTar(ctx, cfg.seedURL, logf)
		if err != nil {
			fail("seed-cidata", "seed download failed", err)
			return
		}
		if err := appendSeedPartition(target.Path, files, logf); err != nil {
			fail("seed-cidata", "seed partition append failed", err)
			return
		}
		rereadPartitionTable(target.Path, logf)
		rep.post(phaseStep, "seed-cidata", fmt.Sprintf("CIDATA partition appended (%d file(s))", len(files)), "")
	} else {
		logf("provision: no prospect.seed configured; skipping CIDATA partition")
	}

	// --- 6. success -> reboot into the imaged disk ---------------------------
	rep.post(phaseSuccess, "", "image written and seeded; rebooting to disk", "")
	logf("provision: complete; rebooting in %s (control plane's window to set boot-to-disk)", cfg.rebootDelay)
	time.Sleep(cfg.rebootDelay)

	if !isInit {
		logf("provision: not PID 1 — skipping reboot (dev mode)")
		return
	}
	unix.Sync()
	if err := unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART); err != nil {
		logf("provision: reboot failed: %v; powering off instead", err)
	}
	// If Reboot returned at all, fall back to the caller's poweroff path.
}

// maxSeedFileBytes caps each file extracted from the seed tar; NoCloud seeds
// are small YAML documents, so 4 MiB is already generous and keeps a
// misconfigured URL (e.g. pointing at the OS image) from exhausting ramdisk
// memory.
const maxSeedFileBytes = 4 << 20

// fetchSeedTar downloads the NoCloud seed tar and extracts its root-level
// regular files into memory. user-data and meta-data are required (the
// NoCloud datasource needs both); anything else at the root (network-config)
// is passed through. Paths are flattened to their base name, so "./user-data"
// and "user-data" are equivalent.
func fetchSeedTar(ctx context.Context, url string, logf func(string, ...any)) (map[string][]byte, error) {
	logf("seed: GET %s", url)
	resp, err := httpGetWithRetry(ctx, url, logf)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	files := map[string][]byte{}
	tr := tar.NewReader(resp.Body)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read seed tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := path.Base(path.Clean(hdr.Name))
		if name == "." || name == "/" || name == "" {
			continue
		}
		var buf bytes.Buffer
		if _, err := io.Copy(&buf, io.LimitReader(tr, maxSeedFileBytes+1)); err != nil {
			return nil, fmt.Errorf("read %s from seed tar: %w", name, err)
		}
		if buf.Len() > maxSeedFileBytes {
			return nil, fmt.Errorf("seed file %s exceeds %d bytes", name, maxSeedFileBytes)
		}
		files[name] = buf.Bytes()
		logf("seed: extracted %s (%d bytes)", name, buf.Len())
	}
	for _, required := range []string{"user-data", "meta-data"} {
		if _, ok := files[required]; !ok {
			return nil, fmt.Errorf("seed tar is missing %s", required)
		}
	}
	return files, nil
}

// appendSeedPartition appends a FAT32 partition labeled CIDATA to devPath's
// GPT, carrying the seed files — the classic cloud-init NoCloud pattern
// (docs/notes/provisioning-contract.md). The GPT is rewritten for the whole
// disk (image partitions preserved in place, backup header relocated to the
// true end of the disk, sgdisk -e style): raw images carry a GPT sized to the
// image, not to whatever disk they land on.
func appendSeedPartition(devPath string, files map[string][]byte, logf func(string, ...any)) error {
	d, err := diskfs.Open(devPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", devPath, err)
	}
	defer func() { _ = d.Close() }()

	pt, err := d.GetPartitionTable()
	if err != nil {
		return fmt.Errorf("read partition table on %s: %w", devPath, err)
	}
	oldTable, ok := pt.(*gpt.Table)
	if !ok {
		return fmt.Errorf("%s does not carry a GPT (image must be GPT-partitioned)", devPath)
	}

	sector := uint64(oldTable.LogicalSectorSize)
	if sector == 0 {
		sector = 512
	}

	// Fresh table (uninitialized => geometry recomputed for the real device
	// size on write) with the image's partitions copied verbatim.
	newTable := &gpt.Table{
		LogicalSectorSize:  oldTable.LogicalSectorSize,
		PhysicalSectorSize: oldTable.PhysicalSectorSize,
		GUID:               oldTable.GUID,
		ProtectiveMBR:      true,
	}
	var lastEnd uint64
	maxIndex := 0
	for i, p := range oldTable.Partitions {
		if p.Type == gpt.Unused {
			continue
		}
		// go-diskfs preserves each entry's original slot in .Index when
		// reading; fall back to slice position for tables built by hand.
		idx := p.Index
		if idx == 0 {
			idx = i + 1
		}
		if idx > maxIndex {
			maxIndex = idx
		}
		newTable.Partitions = append(newTable.Partitions, &gpt.Partition{
			Index:      idx,
			Start:      p.Start,
			End:        p.End,
			Type:       p.Type,
			Name:       p.Name,
			GUID:       p.GUID,
			Attributes: p.Attributes,
		})
		if p.End > lastEnd {
			lastEnd = p.End
		}
		logf("seed: preserving partition %d %q [%d..%d]", idx, p.Name, p.Start, p.End)
	}
	if len(newTable.Partitions) == 0 {
		return fmt.Errorf("no partitions found on %s after imaging", devPath)
	}

	// CIDATA goes right after the last partition, 1 MiB aligned.
	start := lastEnd + 1
	if rem := start % 2048; rem != 0 {
		start += 2048 - rem
	}
	seedSectors := uint64(seedPartitionSizeMiB) * 1024 * 1024 / sector
	end := start + seedSectors - 1
	// The last usable LBA is bounded by the backup GPT structures at the end
	// of the disk (header + 128*128B of entries).
	diskSectors := uint64(d.Size) / sector
	lastUsable := diskSectors - 1 - 33
	if end > lastUsable {
		return fmt.Errorf("no room for %d MiB CIDATA partition on %s (need up to sector %d, last usable %d)",
			seedPartitionSizeMiB, devPath, end, lastUsable)
	}
	cidataIndex := maxIndex + 1
	newTable.Partitions = append(newTable.Partitions, &gpt.Partition{
		Index: cidataIndex,
		Start: start,
		End:   end,
		Type:  gpt.MicrosoftBasicData,
		Name:  "CIDATA",
	})

	if err := d.Partition(newTable); err != nil {
		return fmt.Errorf("write GPT with CIDATA partition: %w", err)
	}
	logf("seed: CIDATA partition %d at sectors [%d..%d] (%d MiB)", cidataIndex, start, end, seedPartitionSizeMiB)

	fs, err := d.CreateFilesystem(disk.FilesystemSpec{
		Partition:   cidataIndex,
		FSType:      filesystem.TypeFat32,
		VolumeLabel: "CIDATA",
	})
	if err != nil {
		return fmt.Errorf("create CIDATA FAT32: %w", err)
	}
	for name, content := range files {
		w, err := fs.OpenFile("/"+name, os.O_CREATE|os.O_RDWR)
		if err != nil {
			return fmt.Errorf("create %s on CIDATA: %w", name, err)
		}
		if _, err := w.Write(content); err != nil {
			return fmt.Errorf("write %s on CIDATA: %w", name, err)
		}
	}
	logf("seed: wrote %d file(s) to CIDATA", len(files))
	return nil
}
