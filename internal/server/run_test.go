package server

import (
	"bytes"
	"strings"
	"testing"
)

func TestOfflineCommands(t *testing.T) {
	for _, tc := range []struct{ arg, want string }{
		{"help", "Usage:"}, {"--help", "Usage:"}, {"-h", "Usage:"},
		{"version", "proxmox-lxc-mcp "}, {"--version", "proxmox-lxc-mcp "},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			var out bytes.Buffer
			if err := Run(t.Context(), []string{tc.arg}, "dev", &out); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("output = %q", out.String())
			}
		})
	}
}

func TestInvalidArguments(t *testing.T) {
	for _, args := range [][]string{{"unknown"}, {"serve", "unexpected"}, {"version", "extra"}} {
		var out bytes.Buffer
		if err := Run(t.Context(), args, "dev", &out); err == nil || out.Len() != 0 {
			t.Fatalf("args %q: err=%v stdout=%q", args, err, out.String())
		}
	}
}
