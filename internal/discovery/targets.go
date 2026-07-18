package discovery

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// expandTargets turns the user's target list (CIDRs and/or host[:port]) into
// concrete (host, port) pairs. A CIDR expands to every usable host address ×
// each default port; a bare host expands to that host × each default port; a
// host:port yields exactly that pair.
func expandTargets(entries []string, ports []int) ([]target, error) {
	var out []target
	seen := make(map[target]struct{})

	add := func(host string, port int) {
		t := target{host: host, port: port}
		if _, ok := seen[t]; ok {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}

	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}

		// CIDR.
		if strings.Contains(entry, "/") {
			hosts, err := cidrHosts(entry)
			if err != nil {
				return nil, err
			}
			for _, h := range hosts {
				for _, p := range ports {
					add(h, p)
				}
			}
			continue
		}

		// host:port or bare host. SplitHostPort fails on a bare host or a
		// bare IPv6 literal, so fall back to treating the whole entry as a
		// host and fanning out over default ports.
		if host, portStr, err := net.SplitHostPort(entry); err == nil {
			port, perr := strconv.Atoi(portStr)
			if perr != nil {
				return nil, fmt.Errorf("invalid port in target %q: %w", entry, perr)
			}
			add(host, port)
			continue
		}
		for _, p := range ports {
			add(entry, p)
		}
	}
	return out, nil
}

// cidrHosts lists usable host addresses in a CIDR. For blocks larger than /31
// the network and broadcast addresses are skipped; /31 and /32 yield all
// addresses (point-to-point / single host).
func cidrHosts(cidr string) ([]string, error) {
	_, ipNet, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, fmt.Errorf("invalid CIDR %q: %w", cidr, err)
	}

	ones, bits := ipNet.Mask.Size()
	var all []string
	for ip := cloneIP(ipNet.IP.Mask(ipNet.Mask)); ipNet.Contains(ip); incIP(ip) {
		all = append(all, ip.String())
	}

	// Trim network/broadcast for IPv4 blocks wider than /31.
	if bits == 32 && bits-ones >= 2 && len(all) >= 2 {
		all = all[1 : len(all)-1]
	}
	return all, nil
}

func cloneIP(ip net.IP) net.IP {
	dup := make(net.IP, len(ip))
	copy(dup, ip)
	return dup
}

func incIP(ip net.IP) {
	for i := len(ip) - 1; i >= 0; i-- {
		ip[i]++
		if ip[i] != 0 {
			break
		}
	}
}
