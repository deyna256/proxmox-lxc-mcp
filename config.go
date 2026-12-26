package main

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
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
	URL      string
	Token    string
	CAFile   string `yaml:"ca_file"`
	Nodes    []string
	Storages []string
	Bridges  []string
	Pools    []string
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

func loadConfig(path string) (config, error) {
	cfg := config{Mode: "readonly", Transport: "stdio"}
	if path == "" {
		endpoint, token := os.Getenv("PROXMOX_URL"), os.Getenv("PROXMOX_TOKEN")
		if endpoint != "" || token != "" {
			cfg.Connections = map[string]connection{"default": {URL: endpoint, Token: token}}
		}
	} else {
		data, err := os.ReadFile(path)
		if err != nil {
			return config{}, errors.New("cannot read configuration file")
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		var doc yaml.Node
		if yaml.Unmarshal(data, &doc) != nil || !validValues(&doc) ||
			decoder.Decode(&cfg) != nil || decoder.Decode(&doc) != io.EOF {
			return config{}, errors.New("invalid YAML configuration, check field names, types and empty values")
		}
		if len(cfg.Connections) == 0 {
			return config{}, errors.New("at least one connection is required")
		}
	}
	if cfg.Mode != "readonly" || cfg.Transport != "stdio" {
		return config{}, errors.New("only readonly mode over stdio is supported")
	}
	for name, c := range cfg.Connections {
		if ref := envRef.FindStringSubmatch(c.Token); ref != nil {
			c.Token = os.Getenv(ref[1])
		}
		if !validName(name) || !tokenPattern.MatchString(c.Token) {
			return config{}, errors.New("invalid connection name or missing or invalid API token")
		}
		if _, _, err := endpoint(c.URL); err != nil {
			return config{}, err
		}
		for _, list := range [][]string{c.Nodes, c.Storages, c.Bridges, c.Pools} {
			seen := map[string]bool{}
			for _, v := range list {
				if !validName(v) || seen[v] {
					return config{}, errors.New("empty or duplicate allowlist entry")
				}
				seen[v] = true
			}
		}
		cfg.Connections[name] = c
	}
	for name, p := range cfg.Presets {
		if !validName(name) || (p.OS == "") == (p.Template == "") || !validName(p.OS+p.Template) || p.Cores < 0 || p.Memory < 0 || p.Disk < 0 {
			return config{}, errors.New("each preset requires one OS or template and non-negative resource values")
		}
	}
	return cfg, nil
}

func validName(s string) bool { return s != "" && s == strings.TrimSpace(s) }

// A YAML null must never turn an explicit allowlist into an unrestricted one.
func validValues(n *yaml.Node) bool {
	if n.ShortTag() == "!!null" || n.Kind == yaml.AliasNode {
		return false
	}
	for _, child := range n.Content {
		if !validValues(child) {
			return false
		}
	}
	return true
}

func endpoint(raw string) (string, int, error) {
	invalid := errors.New("expected an HTTPS origin with an optional port")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") || (u.Path != "" && u.Path != "/") || strings.HasSuffix(u.Host, ":") {
		return "", 0, invalid
	}
	port := 443
	if u.Port() != "" {
		port, err = strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return "", 0, invalid
		}
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return host, port, nil
}
