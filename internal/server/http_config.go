package server

import (
	"cmp"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

type httpConfig struct {
	Listen  string
	TLSCert string `yaml:"tls_cert"`
	TLSKey  string `yaml:"tls_key"`
	Clients map[string]httpClient
}

type httpClient struct {
	Token                                        string
	Mode                                         string
	Connections, Nodes, Storages, Bridges, Pools allowlist
	Limits                                       limits
	Protected                                    []int64  `yaml:"protected_vmids"`
	DisabledTools                                []string `yaml:"disabled_tools"`
	ConfirmActions                               []string `yaml:"confirm_actions"`
	AutoDownload                                 *bool    `yaml:"auto_download"`
	AllowPrivileged                              *bool    `yaml:"allow_privileged"`
}

var bearerPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{32,256}$`)
var modes = []string{"readonly", "safe", "full"}

func (h *httpConfig) validate(connections map[string]connection) error {
	if h == nil || len(h.Clients) == 0 {
		return errors.New("HTTP requires at least one client")
	}
	h.Listen = cmp.Or(h.Listen, "127.0.0.1:8080")
	addr, err := netip.ParseAddrPort(h.Listen)
	if err != nil || addr.Port() == 0 {
		return errors.New("HTTP listen requires an IP address and port")
	}
	if (h.TLSCert == "") != (h.TLSKey == "") || !addr.Addr().IsLoopback() && h.TLSCert == "" {
		return errors.New("provide both tls_cert and tls_key for HTTPS, required outside loopback")
	}
	seen := make(map[string]bool)
	for _, c := range connections {
		_, secret, _ := strings.Cut(c.Token, "=")
		seen[secret] = true
	}
	for name, c := range h.Clients {
		c.Token = resolveToken(c.Token)
		c.Mode = cmp.Or(c.Mode, "readonly")
		if !validName(name) || name == "stdio" || !slices.Contains(modes, c.Mode) || !bearerPattern.MatchString(c.Token) || seen[c.Token] {
			return errors.New("invalid HTTP client name, mode or duplicate/invalid bearer token")
		}
		seen[c.Token] = true
		if err := validateScope(c.Protected, c.Connections, c.Nodes, c.Storages, c.Bridges, c.Pools); err != nil {
			return err
		}
		for _, id := range c.Connections {
			if _, ok := connections[id]; !ok {
				return errors.New("unknown HTTP client connection")
			}
		}
		if err := validateActions(c.DisabledTools, c.ConfirmActions); err != nil {
			return err
		}
		h.Clients[name] = c
	}
	return nil
}

// Preserve non-nil empty lists: no overlap must deny all.
func (l allowlist) intersect(other allowlist) allowlist {
	if other == nil {
		return l
	}
	out := make(allowlist, 0, len(other))
	for _, v := range other {
		if l.allows(v) {
			out = append(out, v)
		}
	}
	return out
}

func ceiling(a, b int) int {
	if a == 0 || b == 0 {
		return max(a, b)
	}
	return min(a, b)
}

func (cfg config) forClient(name string, client httpClient) config {
	cfg.HTTP = nil
	cfg.caller = name
	if slices.Index(modes, client.Mode) < slices.Index(modes, cfg.Mode) {
		cfg.Mode = client.Mode
	}
	cfg.DisabledTools = slices.Concat(cfg.DisabledTools, client.DisabledTools)
	cfg.ConfirmActions = slices.Concat(cfg.ConfirmActions, client.ConfirmActions)
	connections := cfg.Connections
	cfg.Connections = make(map[string]connection)
	for id, c := range connections {
		if !client.Connections.allows(id) {
			continue
		}
		c.Nodes = c.Nodes.intersect(client.Nodes)
		if c.Nodes.deniesAll() {
			continue
		}
		c.Storages = c.Storages.intersect(client.Storages)
		c.Pools = c.Pools.intersect(client.Pools)
		c.Bridges = c.Bridges.intersect(client.Bridges)
		c.Protected = slices.Concat(c.Protected, client.Protected)
		c.Limits = limits{Cores: ceiling(c.Limits.Cores, client.Limits.Cores), Memory: ceiling(c.Limits.Memory, client.Limits.Memory), Disk: ceiling(c.Limits.Disk, client.Limits.Disk)}
		if client.AllowPrivileged != nil && !*client.AllowPrivileged {
			c.AllowPrivileged = false
		}
		if client.AutoDownload != nil && !*client.AutoDownload {
			c.AutoDownload = client.AutoDownload
		}
		cfg.Connections[id] = c
	}
	return cfg
}
