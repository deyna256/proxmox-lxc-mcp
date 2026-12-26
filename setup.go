package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type editor struct{ label, path, key string }

func setup(cfg config, path string, in io.Reader, out io.Writer) error {
	entry, err := clientEntry(cfg, path)
	if err != nil {
		return err
	}
	var editors []editor
	if dir, err := os.UserConfigDir(); err == nil {
		editors = append(editors, editor{"VS Code", filepath.Join(dir, "Code", "User", "mcp.json"), "servers"})
	}
	if home, err := os.UserHomeDir(); err == nil {
		editors = append(editors, editor{"Cursor", filepath.Join(home, ".cursor", "mcp.json"), "mcpServers"})
	}
	found := false
	reader := bufio.NewReader(in)
	for _, e := range editors {
		if dir, err := os.Stat(filepath.Dir(e.path)); err == nil && dir.IsDir() {
			found = true
			if err := register(e, entry, reader, out); err != nil {
				return err
			}
		}
	}
	if !found {
		fmt.Fprintln(out, "No supported editor profile found. Merge this into VS Code mcp.json (Cursor uses mcpServers).")
		fmt.Fprintln(out, snippet("servers", entry))
	}
	return nil
}

func clientEntry(cfg config, path string) (map[string]any, error) {
	if h := cfg.HTTP; h != nil {
		url := "http://" + h.Listen + "/mcp"
		if h.TLSCert != "" {
			url = "${env:PROXMOX_MCP_URL}"
		}
		return map[string]any{"type": "http", "url": url, "headers": map[string]string{"Authorization": "Bearer ${env:PROXMOX_MCP_TOKEN}"}}, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, errors.New("cannot locate server binary")
	}
	entry := map[string]any{"type": "stdio", "command": exe}
	if path == "" {
		entry["env"] = map[string]string{"PROXMOX_URL": "${env:PROXMOX_URL}", "PROXMOX_TOKEN": "${env:PROXMOX_TOKEN}"}
	} else {
		for _, c := range cfg.Connections {
			if c.CAFile != "" && !filepath.IsAbs(c.CAFile) {
				return nil, errors.New("use an absolute ca_file path before registering with an editor")
			}
		}
		if dest := cfg.Audit.Destination; dest != "" && dest != "stderr" && !filepath.IsAbs(dest) {
			return nil, errors.New("use an absolute audit destination before registering with an editor")
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, errors.New("cannot resolve configuration path")
		}
		entry["args"] = []string{"serve", "--config", abs}
	}
	return entry, nil
}

func snippet(key string, entry map[string]any) string {
	data, _ := json.MarshalIndent(map[string]any{key: map[string]any{name: entry}}, "", "  ")
	return string(data)
}

func register(e editor, entry map[string]any, in *bufio.Reader, out io.Writer) error {
	fallback := func() {
		fmt.Fprintf(out, "%s: merge manually into %q\n%s\n", e.label, e.path, snippet(e.key, entry))
	}
	before, err := profile(e.path)
	if err != nil {
		fallback()
		return nil
	}
	root := map[string]json.RawMessage{}
	servers := map[string]json.RawMessage{}
	if before != nil && (!jsontext.Value(before).IsValid() || json.Unmarshal(before, &root) != nil || root == nil) {
		fallback()
		return nil
	}
	if raw, ok := root[e.key]; ok && (json.Unmarshal(raw, &servers) != nil || servers == nil) {
		fallback()
		return nil
	}
	if current, ok := servers[name]; ok {
		expected, _ := json.Marshal(entry)
		a, b := jsontext.Value(current), jsontext.Value(expected)
		if a.Canonicalize() == nil && b.Canonicalize() == nil && bytes.Equal(a, b) {
			fmt.Fprintf(out, "%s already configured\n", e.label)
		} else {
			fallback()
		}
		return nil
	}
	if _, err := fmt.Fprintf(out, "%s %q\n+ %s\nRegister? [y/N] ", e.label, e.path, strings.ReplaceAll(snippet(e.key, entry), "\n", "\n+ ")); err != nil {
		return err
	}
	answer, err := in.ReadString('\n')
	if err != nil {
		fallback()
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
	default:
		return nil
	}
	servers[name], _ = json.Marshal(entry)
	root[e.key], _ = json.Marshal(servers)
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return errors.New("cannot encode client settings")
	}
	if err := saveProfile(e.path, before, append(data, '\n')); err != nil {
		fallback()
		return errors.New("client settings changed or could not be saved")
	}
	fmt.Fprintf(out, "Registered in %s\n", e.label)
	return nil
}

func profile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular profile")
	}
	return os.ReadFile(path)
}

func saveProfile(path string, before, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".mcp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	now, err := profile(path)
	if err != nil || !bytes.Equal(now, before) || (now == nil) != (before == nil) {
		return errors.New("profile changed")
	}
	return os.Rename(f.Name(), path)
}
