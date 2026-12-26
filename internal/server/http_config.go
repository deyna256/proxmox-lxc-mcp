package server

import (
	"cmp"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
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
	Connections, Nodes, Storages, Bridges, Pools policy.Allowlist
	Limits                                       policy.Limits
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
		if err := policy.ValidateActions(c.DisabledTools, c.ConfirmActions); err != nil {
			return err
		}
		h.Clients[name] = c
	}
	return nil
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
		if !client.Connections.Allows(id) {
			continue
		}
		c.Nodes = c.Nodes.Intersect(client.Nodes)
		if c.Nodes.DeniesAll() {
			continue
		}
		c.Storages = c.Storages.Intersect(client.Storages)
		c.Pools = c.Pools.Intersect(client.Pools)
		c.Bridges = c.Bridges.Intersect(client.Bridges)
		c.Protected = slices.Concat(c.Protected, client.Protected)
		c.Limits = c.Limits.Intersect(client.Limits)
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
