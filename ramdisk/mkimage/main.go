// Command mkimage assembles a minimal UEFI-bootable raw disk image for the
// Prospect provisioning e2e: a GPT disk with a single FAT32 EFI System
// Partition holding GRUB-EFI (as the removable-media fallback loader
// /EFI/BOOT/BOOTX64.EFI), the kernel and the seedboot initramfs. OVMF boots the
// ESP fallback path with no NVRAM boot entry, which is exactly what a
// freshly-imaged disk offers — so this image boots from disk under the lab's
// OVMF guests.
//
// It is host-side build tooling for ramdisk/build-image.sh, kept in Go so the
// GPT+FAT authoring reuses the same go-diskfs the provisioning agent uses to
// append the CIDATA seed partition — one library, one behavior.
//
//	mkimage --efi BOOTX64.EFI --kernel bzImage --initrd initrd.gz \
//	        --out disk.raw --size 268435456 --esp-size 134217728
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/partition/gpt"
)

func main() {
	efi := flag.String("efi", "", "path to BOOTX64.EFI (GRUB standalone)")
	kernel := flag.String("kernel", "", "path to the kernel (bzImage)")
	initrd := flag.String("initrd", "", "path to the initramfs (initrd.gz)")
	out := flag.String("out", "", "output raw image path")
	size := flag.Int64("size", 268435456, "total image size in bytes (default 256 MiB)")
	espSize := flag.Int64("esp-size", 134217728, "ESP size in bytes (default 128 MiB)")
	flag.Parse()

	for name, v := range map[string]string{"--efi": *efi, "--kernel": *kernel, "--initrd": *initrd, "--out": *out} {
		if v == "" {
			die("%s is required", name)
		}
	}
	if err := build(*efi, *kernel, *initrd, *out, *size, *espSize); err != nil {
		die("%v", err)
	}
	fmt.Printf("mkimage: wrote %s (%d bytes, ESP %d bytes)\n", *out, *size, *espSize)
}

func build(efi, kernel, initrd, out string, size, espSize int64) error {
	const sector = 512
	// ESP: start at LBA 2048 (1 MiB), length espSize.
	espStart := uint64(2048)
	espSectors := uint64(espSize) / sector
	espEnd := espStart + espSectors - 1

	f, err := os.Create(out)
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		return err
	}
	_ = f.Close()

	d, err := diskfs.Open(out)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()

	table := &gpt.Table{
		LogicalSectorSize:  sector,
		PhysicalSectorSize: sector,
		ProtectiveMBR:      true,
		Partitions: []*gpt.Partition{
			{Index: 1, Start: espStart, End: espEnd, Type: gpt.EFISystemPartition, Name: "ESP"},
		},
	}
	if err := d.Partition(table); err != nil {
		return fmt.Errorf("write GPT: %w", err)
	}

	fs, err := d.CreateFilesystem(disk.FilesystemSpec{Partition: 1, FSType: filesystem.TypeFat32, VolumeLabel: "ESP"})
	if err != nil {
		return fmt.Errorf("create ESP FAT32: %w", err)
	}

	if err := fs.Mkdir("/EFI"); err != nil {
		return fmt.Errorf("mkdir /EFI: %w", err)
	}
	if err := fs.Mkdir("/EFI/BOOT"); err != nil {
		return fmt.Errorf("mkdir /EFI/BOOT: %w", err)
	}
	for _, cp := range []struct{ src, dst string }{
		{efi, "/EFI/BOOT/BOOTX64.EFI"},
		{kernel, "/kernel"},
		{initrd, "/initrd"},
	} {
		if err := copyInto(fs, cp.src, cp.dst); err != nil {
			return fmt.Errorf("copy %s -> %s: %w", cp.src, cp.dst, err)
		}
	}
	return nil
}

func copyInto(fs filesystem.FileSystem, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	w, err := fs.OpenFile(dst, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, in); err != nil {
		return err
	}
	return nil
}

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "ERROR [mkimage]: "+format+"\n", args...)
	os.Exit(1)
}
