package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/anatol/smart.go"
	"github.com/jaypipes/ghw"
)

// collect gathers the full hardware manifest using ghw (CPU/mem/block/net/gpu)
// and smart.go (per-disk SMART). It never fails hard: each subsystem that
// errors is logged and left empty/zero, because a partial manifest is more
// useful to the operator than none (the server stores whatever arrives).
func collect(logf func(string, ...any)) Manifest {
	m := Manifest{
		SchemaVersion: SchemaVersion,
		SystemUUID:    readProductUUID(logf),
		CollectedAt:   time.Now().UTC().Format(time.RFC3339),
	}

	m.Facts.System = collectSystem(logf)
	m.Facts.CPU = collectCPU(logf)
	m.Facts.Memory = collectMemory(logf)
	m.Facts.Disks = collectDisks(logf)
	m.Facts.NICs = collectNICs(logf)
	m.Facts.PCIGPUs = collectGPUs(logf)
	return m
}

// readProductUUID reads the SMBIOS product UUID the contract keys matching on.
// It comes straight from sysfs (no ghw) so it is available even if DMI parsing
// elsewhere fails, and is lowercased to match the server's lower(system_uuid)
// comparison (docs/notes/inspection-contract.md — Matching).
func readProductUUID(logf func(string, ...any)) string {
	b, err := os.ReadFile("/sys/class/dmi/id/product_uuid")
	if err != nil {
		logf("product_uuid: read failed: %v", err)
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(b)))
}

func collectSystem(logf func(string, ...any)) SystemFacts {
	p, err := ghw.Product()
	if err != nil {
		logf("product: %v", err)
		return SystemFacts{}
	}
	return SystemFacts{
		Manufacturer: p.Vendor,
		Product:      p.Name,
		Serial:       p.SerialNumber,
	}
}

func collectCPU(logf func(string, ...any)) CPUFacts {
	facts := CPUFacts{Arch: runtime.GOARCH}
	c, err := ghw.CPU()
	if err != nil {
		logf("cpu: %v", err)
		return facts
	}
	facts.Cores = int(c.TotalCores)
	facts.Threads = int(c.TotalHardwareThreads)
	facts.Sockets = len(c.Processors)
	if len(c.Processors) > 0 {
		facts.Model = strings.TrimSpace(c.Processors[0].Model)
	}
	return facts
}

func collectMemory(logf func(string, ...any)) MemoryFacts {
	mem, err := ghw.Memory()
	if err != nil {
		logf("memory: %v", err)
		return MemoryFacts{}
	}
	return MemoryFacts{TotalBytes: mem.TotalPhysicalBytes}
}

func collectDisks(logf func(string, ...any)) []Disk {
	block, err := ghw.Block()
	if err != nil {
		logf("block: %v", err)
		return nil
	}
	disks := make([]Disk, 0, len(block.Disks))
	for _, d := range block.Disks {
		// Skip removable/virtual pseudo-disks (loop, the ramdisk's own CD)
		// that are not real host storage.
		if d.IsRemovable || d.DriveType == ghw.DRIVE_TYPE_ODD {
			continue
		}
		disks = append(disks, Disk{
			Name:       d.Name,
			Model:      strings.TrimSpace(d.Model),
			Serial:     strings.TrimSpace(d.SerialNumber),
			SizeBytes:  int64(d.SizeBytes),
			Rotational: d.DriveType == ghw.DRIVE_TYPE_HDD,
			SmartOK:    readSMART(d.Name, logf),
		})
	}
	return disks
}

// readSMART opens the block device and reads SMART health. Returns nil (JSON
// null) when SMART is unavailable — expected on virtio and common on QEMU's
// emulated SATA, which the contract explicitly allows.
func readSMART(name string, logf func(string, ...any)) *bool {
	dev, err := smart.Open("/dev/" + name)
	if err != nil {
		logf("smart %s: open: %v (null — expected on virtio/emulated)", name, err)
		return nil
	}
	defer func() { _ = dev.Close() }()

	if _, err := dev.ReadGenericAttributes(); err != nil {
		logf("smart %s: read: %v (null)", name, err)
		return nil
	}
	ok := true
	return &ok
}

func collectNICs(logf func(string, ...any)) []NIC {
	netInfo, err := ghw.Network()
	if err != nil {
		logf("network: %v", err)
		return nil
	}
	nics := make([]NIC, 0, len(netInfo.NICs))
	for _, n := range netInfo.NICs {
		// Skip loopback and other MAC-less virtual interfaces.
		if n.MACAddress == "" || n.Name == "lo" {
			continue
		}
		nics = append(nics, NIC{
			Name: n.Name,
			MAC:  n.MACAddress,
			// LLDP omitted: passive capture is skipped in this spike (see
			// note in main.go). QEMU user-mode/slirp has no LLDP neighbor to
			// hear anyway, so it would always be nil here.
			LLDP: nil,
		})
	}
	return nics
}

func collectGPUs(logf func(string, ...any)) []PCIGPU {
	g, err := ghw.GPU()
	if err != nil {
		logf("gpu: %v", err)
		return nil
	}
	gpus := make([]PCIGPU, 0, len(g.GraphicsCards))
	for _, card := range g.GraphicsCards {
		if card.DeviceInfo == nil {
			continue
		}
		var vendorID, deviceID, desc string
		if card.DeviceInfo.Vendor != nil {
			vendorID = card.DeviceInfo.Vendor.ID
			desc = card.DeviceInfo.Vendor.Name
		}
		if card.DeviceInfo.Product != nil {
			deviceID = card.DeviceInfo.Product.ID
			if card.DeviceInfo.Product.Name != "" {
				desc = strings.TrimSpace(desc + " " + card.DeviceInfo.Product.Name)
			}
		}
		gpus = append(gpus, PCIGPU{
			VendorID:    vendorID,
			DeviceID:    deviceID,
			Description: desc,
		})
	}
	if len(gpus) == 0 {
		return nil // omit pci_gpus when none, per contract
	}
	return gpus
}

// summaryLine is a one-line human summary for the console log.
func summaryLine(m Manifest) string {
	return fmt.Sprintf("uuid=%s vendor=%q product=%q cpu=%q sockets=%d cores=%d threads=%d mem=%dB disks=%d nics=%d gpus=%d",
		m.SystemUUID, m.Facts.System.Manufacturer, m.Facts.System.Product,
		m.Facts.CPU.Model, m.Facts.CPU.Sockets, m.Facts.CPU.Cores, m.Facts.CPU.Threads,
		m.Facts.Memory.TotalBytes, len(m.Facts.Disks), len(m.Facts.NICs), len(m.Facts.PCIGPUs))
}
