package main

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// allowList is the session policy the agent enforces. Entries come from the
// /run hook payload (see hook.go), in the same form the CLI writes:
//
//	host:port        exact name. The name is dialed as given.
//	*.suffix:port    wildcard name, subdomains only. Dialed as given.
//	cidr:port        IP range, e.g. 10.20.0.0/16:443. A name is allowed only
//	                 if every address it resolves to is inside a range; the
//	                 agent then dials the checked IP.
//
// Port 0 means any port.
type allowList struct {
	names   map[string]bool // "host:port" -> true
	anyPort map[string]bool // "host" -> true, entry given with port 0
	wild    []wildEntry
	cidrs   []cidrEntry
}

type wildEntry struct {
	suffix string // ".eks.amazonaws.com"
	port   int
}

type cidrEntry struct {
	net  *net.IPNet
	port int
}

// lookupIP resolves names for CIDR checks. Tests replace it.
var lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

const resolveTimeout = 5 * time.Second

// parseAllow parses a comma-separated list of entries. Empty entries are ignored.
func parseAllow(s string) (*allowList, error) {
	var entries []string
	for _, e := range strings.Split(s, ",") {
		if e = strings.TrimSpace(e); e != "" {
			entries = append(entries, e)
		}
	}
	return parseEntries(entries)
}

// parseEntries builds an allowList from individual entries.
func parseEntries(entries []string) (*allowList, error) {
	al := &allowList{names: make(map[string]bool), anyPort: make(map[string]bool)}
	for _, entry := range entries {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			i := strings.LastIndex(entry, ":")
			if i < 0 {
				return nil, fmt.Errorf("cidr entry %q: missing :port", entry)
			}
			_, n, err := net.ParseCIDR(entry[:i])
			if err != nil {
				return nil, fmt.Errorf("cidr entry %q: %w", entry, err)
			}
			port, err := parsePort(entry[i+1:])
			if err != nil {
				return nil, fmt.Errorf("cidr entry %q: %w", entry, err)
			}
			al.cidrs = append(al.cidrs, cidrEntry{net: n, port: port})
			continue
		}
		i := strings.LastIndex(entry, ":")
		if i < 0 {
			return nil, fmt.Errorf("name entry %q: missing :port", entry)
		}
		host := entry[:i]
		port, err := parsePort(entry[i+1:])
		if err != nil {
			return nil, fmt.Errorf("name entry %q: %w", entry, err)
		}
		if strings.HasPrefix(host, "*.") {
			al.wild = append(al.wild, wildEntry{suffix: host[1:], port: port})
			continue
		}
		if port == 0 {
			al.anyPort[host] = true
			continue
		}
		al.names[host+":"+strconv.Itoa(port)] = true
	}
	return al, nil
}

func parsePort(s string) (int, error) {
	p, err := strconv.Atoi(s)
	if err != nil || p < 0 || p > 65535 {
		return 0, fmt.Errorf("bad port %q", s)
	}
	return p, nil
}

func portOK(entryPort, port int) bool { return entryPort == 0 || entryPort == port }

// Len returns the number of entries of all kinds.
func (al *allowList) Len() int {
	return len(al.names) + len(al.anyPort) + len(al.wild) + len(al.cidrs)
}

func (al *allowList) cidrOK(ip net.IP, port int) bool {
	for _, c := range al.cidrs {
		if portOK(c.port, port) && c.net.Contains(ip) {
			return true
		}
	}
	return false
}

// dialAddr decides whether target ("host:port") may be dialed. On success it
// returns the address to dial. For an IP or a CIDR-checked name that is the
// checked IP, so the agent never dials an address it did not check.
func (al *allowList) dialAddr(ctx context.Context, target string) (string, bool, string) {
	target = strings.ToLower(target)
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return "", false, "bad target"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return "", false, "bad port"
	}

	if al.names[target] || al.anyPort[host] {
		return target, true, "name rule"
	}
	for _, w := range al.wild {
		if portOK(w.port, port) && strings.HasSuffix(host, w.suffix) && host != w.suffix[1:] {
			return target, true, "wildcard rule"
		}
	}

	if ip := net.ParseIP(host); ip != nil {
		if al.cidrOK(ip, port) {
			return net.JoinHostPort(ip.String(), portStr), true, "cidr rule"
		}
		return "", false, "ip not in any cidr rule"
	}

	if len(al.cidrs) == 0 {
		return "", false, "name not in allowlist"
	}
	rctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	ips, err := lookupIP(rctx, host)
	if err != nil || len(ips) == 0 {
		return "", false, "name did not resolve"
	}
	for _, ip := range ips {
		if !al.cidrOK(ip, port) {
			return "", false, fmt.Sprintf("resolved %s is not in any cidr rule", ip)
		}
	}
	return net.JoinHostPort(ips[0].String(), portStr), true, "all resolved addresses in cidr rules"
}
