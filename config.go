package main

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type config struct {
	Transport   string
	Mode        string
	Connections map[string]connection
	Presets     map[string]preset
}

type connection struct {
	URL      endpoint
	Token    string
	CAFile   string `yaml:"ca_file"`
	Nodes    allowlist
	Storages allowlist
	Bridges  allowlist
	Pools    allowlist
}

type preset struct {
	OS       string
	Template string
	Cores    int
	Memory   int
	Disk     int
}

var tokenPattern = regexp.MustCompile(`^[^@!=\s]+@[^@!=\s]+![^@!=\s]+=[^\s]+$`)
var envRef = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

type allowlist []string

// Omitted lists allow everything visible upstream. Explicit empty lists deny all.
func (l allowlist) deniesAll() bool         { return l != nil && len(l) == 0 }
func (l allowlist) allows(name string) bool { return l == nil || slices.Contains(l, name) }

func (l allowlist) validate() error {
	seen := make(map[string]bool, len(l))
	for _, name := range l {
		if !validName(name) || seen[name] {
			return errors.New("empty or duplicate allowlist entry")
		}
		seen[name] = true
	}
	return nil
}

func loadConfig(path string) (config, error) {
	cfg := config{Mode: "readonly", Transport: "stdio"}
	if path == "" {
		if err := cfg.fromEnv(); err != nil {
			return config{}, err
		}
	} else if err := cfg.fromFile(path); err != nil {
		return config{}, err
	}
	if err := cfg.validate(); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (cfg *config) fromEnv() error {
	raw, token := os.Getenv("PROXMOX_URL"), os.Getenv("PROXMOX_TOKEN")
	if raw == "" && token == "" {
		return nil
	}
	var c connection
	if err := c.URL.UnmarshalText([]byte(raw)); err != nil {
		return err
	}
	c.Token = token
	cfg.Connections = map[string]connection{"default": c}
	return nil
}

func (cfg *config) fromFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return errors.New("cannot read configuration file")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil || !validValues(&doc) ||
		decoder.Decode(cfg) != nil || decoder.Decode(&doc) != io.EOF {
		return errors.New("invalid YAML configuration, check field names, types and empty values")
	}
	if len(cfg.Connections) == 0 {
		return errors.New("at least one connection is required")
	}
	cfg.resolveTokens()
	return nil
}

func (cfg config) resolveTokens() {
	for name, c := range cfg.Connections {
		if ref := envRef.FindStringSubmatch(c.Token); ref != nil {
			c.Token = os.Getenv(ref[1])
			cfg.Connections[name] = c
		}
	}
}

func (cfg config) validate() error {
	if cfg.Mode != "readonly" || cfg.Transport != "stdio" {
		return errors.New("only readonly mode over stdio is supported")
	}
	for name, c := range cfg.Connections {
		if !validName(name) || c.URL.host == "" || !tokenPattern.MatchString(c.Token) {
			return errors.New("invalid connection name, URL or API token")
		}
		for _, list := range []allowlist{c.Nodes, c.Storages, c.Bridges, c.Pools} {
			if err := list.validate(); err != nil {
				return err
			}
		}
	}
	for name, p := range cfg.Presets {
		if !validName(name) || (p.OS == "") == (p.Template == "") || !validName(p.OS+p.Template) {
			return errors.New("each preset requires a name and one OS or template")
		}
		if p.Cores < 0 || p.Memory < 0 || p.Disk < 0 {
			return errors.New("preset resources cannot be negative")
		}
	}
	return nil
}

func validName(s string) bool { return s != "" && s == strings.TrimSpace(s) }

// Check tags before decoding. YAML otherwise truncates floats, coerces
// list entries to strings and treats null as an omitted allowlist.
func validValues(n *yaml.Node) bool {
	switch n.Kind {
	case yaml.ScalarNode:
		return n.ShortTag() == "!!str" || n.ShortTag() == "!!int"
	case yaml.SequenceNode:
		for _, v := range n.Content {
			if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!str" {
				return false
			}
		}
		return true
	case yaml.AliasNode:
		return false
	}
	for _, child := range n.Content {
		if !validValues(child) {
			return false
		}
	}
	return true
}

type endpoint struct {
	host string
	port int
}

func (e *endpoint) UnmarshalText(text []byte) error {
	raw := string(text)
	invalid := errors.New("expected an HTTPS origin with an optional port")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") || (u.Path != "" && u.Path != "/") || strings.HasSuffix(u.Host, ":") {
		return invalid
	}
	port := 443
	if u.Port() != "" {
		port, err = strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return invalid
		}
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	*e = endpoint{host: host, port: port}
	return nil
}
