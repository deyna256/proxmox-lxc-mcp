// Package editor registers MCP servers in local editor profiles.
package editor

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

// Register previews each profile change and writes only after confirmation.
func Register(name string, settings map[string]any, in io.Reader, out io.Writer) error {
	entry, err := json.Marshal(settings)
	if err != nil {
		return errors.New("cannot encode MCP server entry")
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
			if err := register(e, name, entry, reader, out); err != nil {
				return err
			}
		}
	}
	if !found {
		fmt.Fprintln(out, "No supported editor profile found. Merge this into VS Code mcp.json (Cursor uses mcpServers).")
		fmt.Fprintln(out, snippet("servers", name, entry))
	}
	return nil
}

func snippet(key, name string, entry json.RawMessage) string {
	data, _ := json.MarshalIndent(map[string]any{key: map[string]any{name: entry}}, "", "  ")
	return string(data)
}

func register(e editor, name string, entry json.RawMessage, in *bufio.Reader, out io.Writer) error {
	fallback := func() {
		fmt.Fprintf(out, "%s: merge manually into %q\n%s\n", e.label, e.path, snippet(e.key, name, entry))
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
		a, b := jsontext.Value(current), jsontext.Value(entry).Clone()
		if a.Canonicalize() == nil && b.Canonicalize() == nil && bytes.Equal(a, b) {
			fmt.Fprintf(out, "%s already configured\n", e.label)
		} else {
			fallback()
		}
		return nil
	}
	if _, err := fmt.Fprintf(out, "%s %q\n+ %s\nRegister? [y/N] ", e.label, e.path, strings.ReplaceAll(snippet(e.key, name, entry), "\n", "\n+ ")); err != nil {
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
	servers[name] = entry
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
