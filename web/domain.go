package web

import (
	"fmt"
	"net"
	"sort"
	"strings"
)

// siteHosts maps host labels to registered Sites. Hosts are never configured:
// the reverse proxy decides which hosts reach the process, and each request
// is mapped by its own labels.
type siteHosts struct {
	labels     map[string]string // lower-case name or alias -> Site name
	fallback   string            // the Default Site, when one is registered
	single     bool              // no Site registered: one site serves every host
	hasDefault bool
}

func compileSiteHosts(sites map[string]Site) (siteHosts, error) {
	if len(sites) == 0 {
		return siteHosts{single: true}, nil
	}
	hosts := siteHosts{labels: make(map[string]string)}
	add := func(label, site string) error {
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" {
			return nil
		}
		if strings.ContainsAny(label, ".:*/ ") {
			return fmt.Errorf("web site %q: %q is not a host label", site, label)
		}
		if previous, exists := hosts.labels[label]; exists && previous != site {
			return fmt.Errorf("web sites %q and %q both answer to %q", previous, site, label)
		}
		hosts.labels[label] = site
		return nil
	}
	names := make([]string, 0, len(sites))
	for name := range sites {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		site := sites[name]
		if err := add(name, name); err != nil {
			return siteHosts{}, err
		}
		for _, alias := range site.Aliases {
			if err := add(alias, name); err != nil {
				return siteHosts{}, err
			}
		}
		if site.Default {
			if hosts.hasDefault {
				return siteHosts{}, fmt.Errorf("web sites %q and %q are both Default", hosts.fallback, name)
			}
			hosts.fallback, hosts.hasDefault = name, true
		}
	}
	// A process that loads one Site (for example a profile that runs only
	// "admin" on its own port) serves it for every host.
	if !hosts.hasDefault && len(names) == 1 {
		hosts.fallback, hosts.hasDefault = names[0], true
	}
	return hosts, nil
}

// match returns the Site for a request host and the index of the host label
// that selected it, or -1 when the Default Site answered.
func (h siteHosts) match(rawHost string) (site string, label int, ok bool) {
	if h.single {
		return "", -1, true
	}
	labels := hostLabels(rawHost)
	for index, value := range labels {
		if name, exists := h.labels[value]; exists {
			return name, index, true
		}
	}
	return h.fallback, -1, h.hasDefault
}

// hostLabels splits a request host into lower-case labels. IP addresses have
// no labels: their numbers never name a Site.
func hostLabels(rawHost string) []string {
	host := normalizeHost(rawHost)
	if host == "" || net.ParseIP(strings.Trim(host, "[]")) != nil {
		return nil
	}
	return strings.Split(host, ".")
}

// normalizeHost removes the port and the trailing dot and lower-cases.
func normalizeHost(raw string) string {
	host := strings.ToLower(strings.TrimSpace(raw))
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	return strings.TrimSuffix(host, ".")
}

func (s *serverState) siteForHost(rawHost string) (string, bool) {
	site, _, ok := s.hosts.match(rawHost)
	return site, ok
}
