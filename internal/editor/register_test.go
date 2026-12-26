package editor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistration(t *testing.T) {
	const name = "proxmox-lxc-mcp"
	path := filepath.Join(t.TempDir(), "mcp.json")
	original := `{"editor":9007199254740993,"servers":{"other":{"env":{"KEY":"private"}}}}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	client := editor{"VS Code", path, "servers"}
	entry := json.RawMessage(`{"type":"stdio","command":"example"}`)
	attempt := func(answer string) string {
		t.Helper()
		var out bytes.Buffer
		if err := register(client, name, entry, bufio.NewReader(strings.NewReader(answer)), &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "private") {
			t.Fatal("exposed other settings")
		}
		return out.String()
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if !strings.Contains(attempt(""), "merge manually") || read() != original {
		t.Fatal("missing fallback on EOF")
	}
	if !strings.Contains(attempt("n\n"), name) || read() != original {
		t.Fatal("decline modified file or no diff")
	}
	attempt("yes\n")
	updated := read()
	if !json.Valid([]byte(updated)) || !strings.Contains(updated, name) || !strings.Contains(updated, "private") || !strings.Contains(updated, "9007199254740993") {
		t.Fatal("lost unrelated settings")
	}
	if !strings.Contains(attempt("yes\n"), "already") || read() != updated {
		t.Fatal("not idempotent")
	}
	for _, bad := range []string{`{"servers":{"proxmox-lxc-mcp":{"command":"private"}}}`, `{"servers":{},"servers":{}}`, `{// comment
 }`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(attempt("yes\n"), name) || read() != bad {
			t.Fatal("expected manual fallback")
		}
	}
}

func TestInvalidEntry(t *testing.T) {
	var out bytes.Buffer
	err := Register("test", map[string]any{"invalid": make(chan int)}, strings.NewReader(""), &out)
	if err == nil || out.Len() != 0 {
		t.Fatalf("invalid entry: err=%v output=%q", err, out.String())
	}
}
