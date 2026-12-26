package server

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/deyna256/proxmox-lxc-mcp/internal/editor"
)

func setup(cfg config, path string, in io.Reader, out io.Writer) error {
	entry, err := clientEntry(cfg, path)
	if err != nil {
		return err
	}
	return editor.Register(name, entry, in, out)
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
