package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
	"unsafe"

	"github.com/insomniacslk/dhcp/dhcpv4/nclient4"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// mountPseudoFS mounts the pseudo-filesystems the agent needs as PID 1 in a
// bare initramfs: /proc and /sys (ghw reads both), and devtmpfs on /dev (so
// block-device nodes like /dev/sda exist for smart.go). Already-mounted or
// unsupported mounts are logged and skipped, never fatal.
func mountPseudoFS(logf func(string, ...any)) {
	type mnt struct{ src, dst, fstype string }
	for _, m := range []mnt{
		{"proc", "/proc", "proc"},
		{"sysfs", "/sys", "sysfs"},
		{"devtmpfs", "/dev", "devtmpfs"},
	} {
		if err := os.MkdirAll(m.dst, 0o755); err != nil {
			logf("mount: mkdir %s: %v", m.dst, err)
		}
		if err := unix.Mount(m.src, m.dst, m.fstype, 0, ""); err != nil {
			// EBUSY simply means it is already mounted (some initramfs setups
			// pre-mount /proc) — not an error worth failing the boot over.
			if err == unix.EBUSY {
				continue
			}
			logf("mount %s on %s: %v", m.fstype, m.dst, err)
		}
	}
}

// seedEntropy credits the kernel entropy pool via the RNDADDENTROPY ioctl so
// getrandom(2) unblocks. A freshly booted tiny VM has no interrupt sources to
// initialize the crng (measured: still uninitialized after 2+ minutes in the
// QEMU lab), and the DHCP client blocks on crypto/rand for its transaction
// id. The seed here is clock jitter — lab-grade, NOT cryptographically
// strong; fine for DHCP xids, and a production ramdisk should carry
// virtio_rng / rely on RDRAND (random.trust_cpu=on is also set on the ISO's
// cmdline) before any key material is generated in-guest.
func seedEntropy(logf func(string, ...any)) {
	f, err := os.OpenFile("/dev/urandom", os.O_WRONLY, 0)
	if err != nil {
		logf("entropy: open /dev/urandom: %v", err)
		return
	}
	defer func() { _ = f.Close() }()

	const words = 64
	pool := struct {
		entropyCount int32
		bufSize      int32
		buf          [words]uint32
	}{entropyCount: words * 32, bufSize: words * 4}

	seed := uint64(time.Now().UnixNano())
	for i := range pool.buf {
		// A few clock samples per word: the low bits of successive
		// UnixNano reads carry genuine scheduling/TSC jitter.
		for range 16 {
			seed = seed*6364136223846793005 + uint64(time.Now().UnixNano())
		}
		pool.buf[i] = uint32(seed>>32) ^ uint32(seed)
	}

	_, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(),
		uintptr(unix.RNDADDENTROPY), uintptr(unsafe.Pointer(&pool)))
	if errno != 0 {
		logf("entropy: RNDADDENTROPY: %v", errno)
		return
	}
	logf("entropy: credited %d bits to the kernel pool", words*32)
}

// moduleDir is where build-iso.sh stages the decompressed kernel modules and
// their load order inside the initramfs.
const moduleDir = "/modules"

// loadModules inserts the kernel modules staged in /modules in the order given
// by /modules/load-order (dependencies first, computed at ISO-build time from
// modules.dep). The nixpkgs stock kernel builds virtio/AHCI/SCSI as modules,
// so without this the ramdisk would see no disks or NICs. Modules are shipped
// pre-decompressed (the kernel lacks CONFIG_MODULE_DECOMPRESS), so a plain
// finit_module with no flags is enough. Errors are logged, not fatal: an
// already-present (builtin) module returns EEXIST, and a missing optional
// driver should not stop the ones that do load.
func loadModules(logf func(string, ...any)) {
	order, err := os.ReadFile(moduleDir + "/load-order")
	if err != nil {
		logf("modules: no load-order (%v); assuming drivers are builtin", err)
		return
	}
	loaded := 0
	for _, name := range strings.Fields(string(order)) {
		path := moduleDir + "/" + name
		f, err := os.Open(path)
		if err != nil {
			logf("modules: open %s: %v", name, err)
			continue
		}
		err = unix.FinitModule(int(f.Fd()), "", 0)
		_ = f.Close()
		switch err {
		case nil:
			loaded++
		case unix.EEXIST:
			// Already loaded / builtin — fine.
		default:
			logf("modules: insert %s: %v", name, err)
		}
	}
	logf("modules: loaded %d module(s)", loaded)
	// Give devtmpfs/udev-less hotplug a moment to create /dev nodes and
	// register net devices before we enumerate them.
	time.Sleep(1 * time.Second)
}

// bringUpNetwork brings every non-loopback interface up and runs a DHCP
// exchange on each until one succeeds, then applies the lease (address +
// default route). Returns the configured interface name, or an error if no
// interface could be brought online within the overall deadline.
//
// This exercises a real DHCPv4 DISCOVER/REQUEST (insomniacslk/dhcp, the
// library docs/04 §3 blesses for the DHCP path); QEMU user-mode/slirp answers
// from 10.0.2.2 and hands out 10.0.2.15/24, which is exactly the network the
// inspection contract's baked-in prospect.server=http://10.0.2.2:PORT targets.
func bringUpNetwork(ctx context.Context, logf func(string, ...any)) (string, error) {
	// Loopback up first (harmless, and some tooling expects it).
	if lo, err := netlink.LinkByName("lo"); err == nil {
		_ = netlink.LinkSetUp(lo)
	}

	links, err := netlink.LinkList()
	if err != nil {
		return "", fmt.Errorf("list links: %w", err)
	}

	var candidates []netlink.Link
	for _, l := range links {
		attrs := l.Attrs()
		if attrs.Name == "lo" || len(attrs.HardwareAddr) == 0 {
			continue
		}
		if err := netlink.LinkSetUp(l); err != nil {
			logf("net: set %s up: %v", attrs.Name, err)
			continue
		}
		logf("net: %s up (mac %s)", attrs.Name, attrs.HardwareAddr)
		candidates = append(candidates, l)
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no usable network interfaces found")
	}

	// Give links a moment to report carrier before soliciting DHCP.
	time.Sleep(500 * time.Millisecond)

	for _, l := range candidates {
		name := l.Attrs().Name
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := dhcpConfigure(ctx, l, logf); err != nil {
			logf("net: dhcp on %s failed: %v", name, err)
			continue
		}
		logf("net: %s configured via DHCP", name)
		return name, nil
	}
	return "", fmt.Errorf("DHCP failed on all %d interface(s)", len(candidates))
}

// dhcpConfigure runs one DHCP exchange on a link and applies the resulting
// lease to the kernel (address, netmask, default route).
func dhcpConfigure(ctx context.Context, link netlink.Link, logf func(string, ...any)) error {
	name := link.Attrs().Name
	client, err := nclient4.New(name)
	if err != nil {
		return fmt.Errorf("dhcp client: %w", err)
	}
	defer func() { _ = client.Close() }()

	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	lease, err := client.Request(reqCtx)
	if err != nil {
		return fmt.Errorf("dhcp request: %w", err)
	}
	ack := lease.ACK
	ip := ack.YourIPAddr
	mask := ack.SubnetMask()
	if ip == nil || ip.IsUnspecified() {
		return fmt.Errorf("dhcp lease has no address")
	}
	if len(mask) == 0 {
		mask = net.CIDRMask(24, 32) // slirp default; sane fallback
	}
	logf("net: %s lease ip=%s mask=%s routers=%v", name, ip, net.IP(mask), ack.Router())

	addr := &netlink.Addr{IPNet: &net.IPNet{IP: ip, Mask: mask}}
	if err := netlink.AddrReplace(link, addr); err != nil {
		return fmt.Errorf("set address %s: %w", addr, err)
	}

	for _, gw := range ack.Router() {
		route := &netlink.Route{LinkIndex: link.Attrs().Index, Gw: gw} // Dst nil = default route
		if err := netlink.RouteReplace(route); err != nil {
			logf("net: add default route via %s: %v", gw, err)
			continue
		}
		logf("net: default route via %s", gw)
		break
	}
	return nil
}

// powerOff flushes filesystem buffers and powers the machine off. As PID 1
// this is the only sanctioned way to end the inspection — returning from init
// would panic the kernel.
func powerOff(logf func(string, ...any)) {
	logf("powering off")
	unix.Sync()
	if err := unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF); err != nil {
		logf("poweroff failed: %v; halting", err)
		// Last resort: spin so the kernel doesn't panic on init exit.
		select {}
	}
}
