// Command seedboot is the tiny "operating system" that Prospect's
// provisioning e2e writes to disk and boots — a cloud-init-compatible first-boot
// shim, not a general OS. It exists so hack/e2e/provision-e2e.sh can prove, on
// real UEFI/OVMF hardware-emulation, that:
//
//  1. the raw image the provisioning agent streamed to disk actually boots from
//     that disk (GRUB-EFI in the ESP -> this kernel + initramfs), and
//  2. the NoCloud seed the agent wrote to the CIDATA partition is consumed:
//     it sets the hostname from meta-data and executes the user-data runcmd.
//
// It is deliberately minimal — a genuine cloud-init would be far larger than the
// thing under test. seedboot understands exactly the NoCloud subset the spike
// needs (local-hostname + `runcmd:` curl lines) and runs as PID 1 (/init) in the
// image's initramfs. After applying the seed it idles forever, so the domain
// stays "running" — the e2e's proof that the machine booted from disk (not the
// provisioning ISO).
//
// Networking is static (10.0.2.15/24 via 10.0.2.2): QEMU user-mode/slirp always
// hands out that lease, so the shim needs no DHCP client and no entropy dance —
// it just brings the link up and configures the address, which is far more
// deterministic under TCG than a DHCP exchange.
package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func main() {
	logf := logger()
	logf("seedboot starting (pid=%d) — Prospect provisioned-OS cloud-init shim", os.Getpid())

	mountPseudoFS(logf)
	loadModules(logf)
	if err := bringUpNetworkStatic(logf); err != nil {
		logf("network: %v (runcmd HTTP calls will fail)", err)
	}

	seed, dev, err := findSeed(logf)
	if err != nil {
		logf("seed: %v — nothing to apply", err)
	} else {
		logf("seed: found NoCloud seed on %s (user-data %d B, meta-data %d B)",
			dev, len(seed.userData), len(seed.metaData))
		applySeed(seed, logf)
	}

	logf("seedboot: first-boot complete; idling (domain stays powered on)")
	// Idle forever. Returning from PID 1 panics the kernel; the e2e wants the
	// domain to stay "running" as proof it booted from disk.
	for {
		time.Sleep(time.Hour)
	}
}

func logger() func(string, ...any) {
	return func(format string, args ...any) {
		fmt.Printf("[seedboot %s] %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
	}
}

// mountPseudoFS mounts /proc, /sys and devtmpfs on /dev so we can read block
// devices and network state as PID 1 in a bare initramfs.
func mountPseudoFS(logf func(string, ...any)) {
	for _, m := range []struct{ src, dst, fstype string }{
		{"proc", "/proc", "proc"},
		{"sysfs", "/sys", "sysfs"},
		{"devtmpfs", "/dev", "devtmpfs"},
	} {
		_ = os.MkdirAll(m.dst, 0o755)
		if err := unix.Mount(m.src, m.dst, m.fstype, 0, ""); err != nil && err != unix.EBUSY {
			logf("mount %s on %s: %v", m.fstype, m.dst, err)
		}
	}
}

// loadModules inserts the decompressed kernel modules staged in /modules by the
// image builder, in /modules/load-order (deps first). The stock nixpkgs kernel
// builds virtio/AHCI/vfat as modules, so without this the shim sees no disk,
// no NIC and cannot mount the CIDATA (vfat) seed.
func loadModules(logf func(string, ...any)) {
	order, err := os.ReadFile("/modules/load-order")
	if err != nil {
		logf("modules: no load-order (%v); assuming builtin", err)
		return
	}
	loaded := 0
	for _, name := range strings.Fields(string(order)) {
		f, err := os.Open("/modules/" + name)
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
			// already loaded/builtin
		default:
			logf("modules: insert %s: %v", name, err)
		}
	}
	logf("modules: loaded %d module(s)", loaded)
	// Give devtmpfs a moment to create /dev/sd* and register the NIC.
	time.Sleep(1 * time.Second)
}

// bringUpNetworkStatic brings the first real NIC up and assigns the fixed slirp
// lease (10.0.2.15/24, gw 10.0.2.2). Deterministic and DHCP-free — see the
// package doc for why static beats DHCP here.
func bringUpNetworkStatic(logf func(string, ...any)) error {
	if lo, err := netlink.LinkByName("lo"); err == nil {
		_ = netlink.LinkSetUp(lo)
	}
	links, err := netlink.LinkList()
	if err != nil {
		return fmt.Errorf("list links: %w", err)
	}
	for _, l := range links {
		a := l.Attrs()
		if a.Name == "lo" || len(a.HardwareAddr) == 0 {
			continue
		}
		if err := netlink.LinkSetUp(l); err != nil {
			logf("net: set %s up: %v", a.Name, err)
			continue
		}
		addr := &netlink.Addr{IPNet: &net.IPNet{IP: net.IPv4(10, 0, 2, 15), Mask: net.CIDRMask(24, 32)}}
		if err := netlink.AddrReplace(l, addr); err != nil {
			logf("net: address on %s: %v", a.Name, err)
			continue
		}
		gw := net.IPv4(10, 0, 2, 2)
		route := &netlink.Route{LinkIndex: a.Index, Gw: gw}
		if err := netlink.RouteReplace(route); err != nil {
			logf("net: default route on %s: %v", a.Name, err)
		}
		logf("net: %s up, ip=10.0.2.15/24 gw=10.0.2.2 (mac %s)", a.Name, a.HardwareAddr)
		return nil
	}
	return fmt.Errorf("no usable network interface found")
}

// seed is the parsed NoCloud payload the shim cares about.
type seed struct {
	userData []byte
	metaData []byte
}

// findSeed locates the NoCloud CIDATA partition by trying to mount each block
// partition as vfat and looking for a user-data file. No udev/by-partlabel in a
// bare initramfs, so we enumerate /sys/class/block partitions and probe them.
func findSeed(logf func(string, ...any)) (seed, string, error) {
	_ = os.MkdirAll("/mnt", 0o755)
	entries, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return seed{}, "", fmt.Errorf("list block devices: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		// Only partitions carry a "partition" attribute file.
		if _, err := os.Stat("/sys/class/block/" + name + "/partition"); err != nil {
			continue
		}
		dev := "/dev/" + name
		if err := unix.Mount(dev, "/mnt", "vfat", unix.MS_RDONLY, ""); err != nil {
			continue
		}
		ud, uerr := os.ReadFile("/mnt/user-data")
		md, _ := os.ReadFile("/mnt/meta-data")
		_ = unix.Unmount("/mnt", 0)
		if uerr != nil {
			continue
		}
		logf("seed: mounted %s (vfat) and read NoCloud files", dev)
		return seed{userData: ud, metaData: md}, dev, nil
	}
	return seed{}, "", fmt.Errorf("no vfat partition with user-data found")
}

// applySeed applies the NoCloud subset the spike proves: set the hostname from
// meta-data (local-hostname) or user-data (hostname), then run each `runcmd`
// curl line as an HTTP GET. That GET reaching the e2e stub is the end-to-end
// proof that the seed the agent wrote was consumed on first boot.
func applySeed(s seed, logf func(string, ...any)) {
	if h := hostnameFrom(s); h != "" {
		if err := unix.Sethostname([]byte(h)); err != nil {
			logf("seed: sethostname %q: %v", h, err)
		} else {
			logf("seed: hostname set to %q", h)
		}
	}
	for _, u := range runcmdURLs(s.userData) {
		logf("seed: runcmd -> GET %s", u)
		if err := httpGet(u); err != nil {
			logf("seed: runcmd GET failed: %v", err)
		} else {
			logf("seed: runcmd GET ok")
		}
	}
}

// hostnameFrom pulls a hostname from meta-data (local-hostname:) first, then
// user-data (hostname:) — the two places NoCloud conventionally carries it.
func hostnameFrom(s seed) string {
	if h := scalarValue(s.metaData, "local-hostname"); h != "" {
		return h
	}
	return scalarValue(s.userData, "hostname")
}

// scalarValue returns the value of a top-level `key: value` line (YAML scalar),
// trimmed of quotes — enough for the flat NoCloud fields we read.
func scalarValue(data []byte, key string) string {
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if rest, ok := strings.CutPrefix(line, key+":"); ok {
			return strings.Trim(strings.TrimSpace(rest), `"'`)
		}
	}
	return ""
}

// runcmdURLs extracts the URL from each `runcmd:` list item that invokes curl.
// It accepts the two common cloud-config spellings:
//
//	runcmd:
//	  - curl -sf "http://host/path"
//	  - ["curl", "-sf", "http://host/path"]
func runcmdURLs(userData []byte) []string {
	var urls []string
	sc := bufio.NewScanner(strings.NewReader(string(userData)))
	inRuncmd := false
	for sc.Scan() {
		raw := sc.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "runcmd:" {
			inRuncmd = true
			continue
		}
		if inRuncmd {
			// A non-indented, non-list line ends the runcmd block.
			if !strings.HasPrefix(raw, " ") && !strings.HasPrefix(raw, "\t") && trimmed != "" {
				break
			}
			if !strings.HasPrefix(trimmed, "-") {
				continue
			}
			if !hasCurlToken(trimmed) {
				continue
			}
			if u := firstURL(trimmed); u != "" {
				urls = append(urls, u)
			}
		}
	}
	return urls
}

// hasCurlToken reports whether the line invokes curl as a command word (not
// merely containing the substring, e.g. "not-a-curl").
func hasCurlToken(line string) bool {
	for _, tok := range strings.FieldsFunc(line, func(r rune) bool {
		return r == ' ' || r == '"' || r == '\'' || r == ',' || r == '[' || r == ']'
	}) {
		if tok == "curl" {
			return true
		}
	}
	return false
}

// firstURL returns the first http(s) URL in a line, stripped of surrounding
// quotes, commas and brackets.
func firstURL(line string) string {
	for _, tok := range strings.FieldsFunc(line, func(r rune) bool {
		return r == ' ' || r == '"' || r == '\'' || r == ',' || r == '[' || r == ']'
	}) {
		if strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") {
			return tok
		}
	}
	return ""
}

func httpGet(url string) error {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
