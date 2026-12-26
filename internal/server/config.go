package server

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
	version        string
	HTTP           *httpConfig
	caller         string
	Defaults       preset
	DisabledTools  []string `yaml:"disabled_tools"`
	ConfirmActions []string `yaml:"confirm_actions"`
	Audit          struct{ Destination string }

	Transport   string
	Mode        string
	Connections map[string]connection
	Presets     map[string]preset
}

type connection struct {
	Defaults        preset
	AutoDownload    *bool   `yaml:"auto_download"`
	Protected       []int64 `yaml:"protected_vmids"`
	AllowPrivileged bool    `yaml:"allow_privileged"`
	Limits          limits

	URL      endpoint
	Token    string
	CAFile   string `yaml:"ca_file"`
	Nodes    allowlist
	Storages allowlist
	Bridges  allowlist
	Pools    allowlist
}

type preset struct {
	Node            string
	Storage         string
	TemplateStorage string `yaml:"template_storage"`
	Pool            string
	Swap            *int
	Start           *bool
	Onboot          *bool
	Unprivileged    *bool
	OS              string
	Template        string
	Cores           int
	Memory          int
	Disk            int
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
	if yaml.Unmarshal(data, &doc) != nil || !validValues(&doc, "") ||
		decoder.Decode(cfg) != nil || decoder.Decode(&doc) != io.EOF {
		return errors.New("invalid YAML configuration, check field names, types and empty values")
	}
	if len(cfg.Connections) == 0 {
		return errors.New("at least one connection is required")
	}
	for name, c := range cfg.Connections {
		c.Token = resolveToken(c.Token)
		cfg.Connections[name] = c
	}
	return nil
}

func resolveToken(token string) string {
	if ref := envRef.FindStringSubmatch(token); ref != nil {
		return os.Getenv(ref[1])
	}
	return token
}

func validateScope(ids []int64, lists ...allowlist) error {
	for _, id := range ids {
		if id <= 0 {
			return errors.New("invalid protected VMID")
		}
	}
	for _, list := range lists {
		if err := list.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (cfg config) validate() error {
	if !slices.Contains(modes, cfg.Mode) || cfg.Transport != "http" && (cfg.Transport != "stdio" || cfg.HTTP != nil) {
		return errors.New("expected readonly, safe or full mode over stdio or http")
	}
	if cfg.Transport == "http" {
		if err := cfg.HTTP.validate(cfg.Connections); err != nil {
			return err
		}
	}
	if err := validateActions(cfg.DisabledTools, cfg.ConfirmActions); err != nil {
		return err
	}
	if !cfg.Defaults.valid() {
		return errors.New("invalid server defaults")
	}
	for name, c := range cfg.Connections {
		if !c.Defaults.valid() {
			return errors.New("invalid connection defaults")
		}
		if !validName(name) || c.URL.host == "" || !tokenPattern.MatchString(c.Token) {
			return errors.New("invalid connection name, URL or API token")
		}
		if err := validateScope(c.Protected, c.Nodes, c.Storages, c.Bridges, c.Pools); err != nil {
			return err
		}
	}
	for name, p := range cfg.Presets {
		if !validName(name) || (p.OS == "") == (p.Template == "") || !validName(p.OS+p.Template) {
			return errors.New("each preset requires a name and one OS or template")
		}
		if !p.valid() {
			return errors.New("invalid preset resources")
		}
	}
	return nil
}

func (p preset) valid() bool {
	return (p.OS == "" || p.Template == "") && p.Cores >= 0 && (p.Memory == 0 || p.Memory >= 16) && p.Disk >= 0 && (p.Swap == nil || *p.Swap >= 0)
}

func validName(s string) bool { return s != "" && s == strings.TrimSpace(s) }

// Check tags before decoding. YAML otherwise truncates floats, coerces
// list entries to strings and treats null as an omitted allowlist.
func validValues(n *yaml.Node, key string) bool {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i < len(n.Content); i += 2 {
			field := n.Content[i]
			if field.ShortTag() != "!!str" || !validValues(n.Content[i+1], field.Value) {
				return false
			}
		}
	case yaml.SequenceNode:
		tag := "!!str"
		if key == "protected_vmids" {
			tag = "!!int"
		}
		for _, v := range n.Content {
			if v.Kind != yaml.ScalarNode || v.ShortTag() != tag {
				return false
			}
		}
	case yaml.ScalarNode:
		switch key {
		case "allow_privileged", "auto_download", "start", "onboot", "unprivileged":
			return n.ShortTag() == "!!bool"
		case "swap":
			return n.ShortTag() == "!!int"
		case "cores", "memory", "disk", "max_cores", "max_disk", "max_memory":
			var limit int
			return n.ShortTag() == "!!int" && n.Decode(&limit) == nil && limit > 0
		default:
			return n.ShortTag() == "!!str" || n.ShortTag() == "!!int"
		}
	case yaml.DocumentNode:
		return len(n.Content) == 1 && validValues(n.Content[0], "")
	default:
		return false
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

func (cfg *config) connection(name string) (connection, error) {
	c, ok := cfg.Connections[name]
	if !ok {
		return connection{}, errors.New("connection unavailable")
	}
	return c, nil
}
