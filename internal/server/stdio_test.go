package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and starts the server")
	}
	binary := buildServer(t)
	for _, args := range [][]string{nil, {"serve"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) { checkStdio(t, binary, args...) })
	}
}

func buildServer(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "server")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-X main.version=1.2.3", "-o", binary, "github.com/deyna256/proxmox-lxc-mcp").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return binary
}

func checkStdio(t *testing.T, binary string, args ...string) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = []string{}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			cancel()
		}
		if err := cmd.Wait(); err != nil {
			t.Errorf("exit: %v, stderr: %s", err, stderr.String())
		}
	}()
	lines := bufio.NewScanner(out)
	send := func(msg string) {
		t.Helper()
		if _, err := fmt.Fprintln(in, msg); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(id int, result any) {
		t.Helper()
		var response struct {
			JSONRPC string
			ID      int
			Result  any
		}
		response.Result = result
		if !lines.Scan() {
			t.Fatalf("missing response %d: %v", id, lines.Err())
		}
		if err := json.Unmarshal(lines.Bytes(), &response); err != nil || response.JSONRPC != "2.0" || response.ID != id || response.Result == nil {
			t.Fatalf("unexpected stdout: %s", lines.Text())
		}
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	var init struct {
		ServerInfo   struct{ Name, Version string }
		Capabilities struct{ Tools *struct{} }
	}
	receive(1, &init)
	if init.ServerInfo.Name != "proxmox-lxc-mcp" || init.ServerInfo.Version != "1.2.3" || init.Capabilities.Tools == nil {
		t.Fatalf("initialize: %+v", init)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	var list struct{ Tools []json.RawMessage }
	receive(2, &list)
	if list.Tools == nil || len(list.Tools) != 0 {
		t.Fatalf("expected empty tool list, got %s", lines.Text())
	}
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	if lines.Scan() || lines.Err() != nil {
		t.Fatalf("expected EOF, got %q (%v)", lines.Text(), lines.Err())
	}
}
