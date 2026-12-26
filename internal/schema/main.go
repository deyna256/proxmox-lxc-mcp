// Command schema extracts the wire contracts used by the server from the
// public Proxmox API viewer. Never execute the downloaded JavaScript.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
)

//go:embed operations.txt
var operations string

type endpoint struct {
	Path     string
	Info     map[string]map[string]any
	Children []endpoint
}

func main() {
	data, err := io.ReadAll(os.Stdin)
	if err == nil {
		data, err = snapshot(data, strings.Split(strings.TrimSpace(operations), "\n"))
	}
	if err == nil {
		_, err = os.Stdout.Write(data)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func snapshot(data []byte, ops []string) ([]byte, error) {
	raw, ok := bytes.CutPrefix(bytes.TrimSpace(data), []byte("const apiSchema ="))
	if !ok {
		return nil, errors.New("expected Proxmox apiSchema assignment")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tree []endpoint
	if err := dec.Decode(&tree); err != nil {
		return nil, fmt.Errorf("decode apiSchema: %w", err)
	}
	if len(tree) == 0 {
		return nil, errors.New("empty API viewer schema")
	}
	if !jsontext.Value(raw[:dec.InputOffset()]).IsValid() {
		return nil, errors.New("invalid or duplicate JSON keys in apiSchema")
	}
	if !bytes.HasPrefix(bytes.TrimSpace(raw[dec.InputOffset():]), []byte(";")) {
		return nil, errors.New("expected semicolon after apiSchema")
	}
	index := make(map[string]map[string]any)
	if err := collect(tree, index); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, op := range ops {
		info := index[op]
		if info == nil {
			fmt.Fprintln(&out, op, "MISSING")
			continue
		}
		for _, key := range []string{"allowtoken", "permissions", "parameters", "returns"} {
			if field, ok := info[key]; ok {
				writeField(&out, op+" "+key, field)
			}
		}
	}
	return out.Bytes(), nil
}

func collect(tree []endpoint, index map[string]map[string]any) error {
	for _, e := range tree {
		for method, info := range e.Info {
			key := method + " " + e.Path
			if _, exists := index[key]; exists {
				return errors.New("duplicate operation in API schema")
			}
			index[key] = info
		}
		if err := collect(e.Children, index); err != nil {
			return err
		}
	}
	return nil
}

// Keep each property on its own line so a single constraint produces a
// focused diff. A property named "description" is itself part of the API.
func writeField(out *bytes.Buffer, path string, value any) {
	if obj, ok := value.(map[string]any); ok {
		obj = maps.Clone(obj)
		delete(obj, "description")
		delete(obj, "typetext")
		delete(obj, "format_description")
		delete(obj, "verbose_description")
		for _, key := range slices.Sorted(maps.Keys(obj)) {
			nested, ok := obj[key].(map[string]any)
			if !ok {
				continue
			}
			delete(obj, key)
			if key == "properties" || key == "format" {
				for _, field := range slices.Sorted(maps.Keys(nested)) {
					writeField(out, path+"."+key+"."+field, nested[field])
				}
			} else {
				writeField(out, path+"."+key, nested)
			}
		}
		value = obj
	}
	raw, _ := json.Marshal(value)
	fmt.Fprintf(out, "%s %s\n", path, raw)
}
