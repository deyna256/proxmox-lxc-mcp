package main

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
	binary := filepath.Join(t.TempDir(), "server")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for _, args := range [][]string{nil, {"serve"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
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
				in.Close()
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
				if !lines.Scan() {
					t.Fatalf("missing response %d: %v", id, lines.Err())
				}
				var response struct {
					JSONRPC string
					ID      int
					Result  json.RawMessage
				}
				if err := json.Unmarshal(lines.Bytes(), &response); err != nil || response.JSONRPC != "2.0" || response.ID != id || len(response.Result) == 0 {
					t.Fatalf("unexpected stdout: %s", lines.Text())
				}
				if err := json.Unmarshal(response.Result, result); err != nil {
					t.Fatal(err)
				}
			}
			send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
			var init struct {
				ServerInfo   struct{ Name, Version string }
				Capabilities struct{ Tools *struct{} }
			}
			receive(1, &init)
			if init.ServerInfo.Name != "proxmox-lxc-mcp" || init.ServerInfo.Version == "" || init.Capabilities.Tools == nil {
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
		})
	}
}
