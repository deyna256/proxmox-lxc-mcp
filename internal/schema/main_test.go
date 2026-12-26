package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestSnapshot(t *testing.T) {
	const fixture = `const apiSchema = [{"path":"/nodes","children":[{"path":"/nodes/{node}/lxc","info":{"POST":{"parameters":{"properties":{"memory":{"type":"integer","description":"RAM","minimum":16},"description":{"type":"string"}}},"returns":{"type":"string"}}}}]}]; ignored();`
	const op = "POST /nodes/{node}/lxc"
	snapshotOf := func(data string) string {
		t.Helper()
		got, err := snapshot([]byte(data), []string{op})
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	baseline := snapshotOf(fixture)
	const want = `POST /nodes/{node}/lxc parameters.properties.description {"type":"string"}
POST /nodes/{node}/lxc parameters.properties.memory {"minimum":16,"type":"integer"}
POST /nodes/{node}/lxc parameters {}
POST /nodes/{node}/lxc returns {"type":"string"}
`
	if baseline != want {
		t.Fatal(baseline)
	}
	if snapshotOf(strings.Replace(fixture, "RAM", "Memory", 1)) != baseline {
		t.Fatal("description noise")
	}
	changed := snapshotOf(strings.Replace(fixture, "16", "32", 1))
	if changed != strings.Replace(want, "16", "32", 1) {
		t.Fatal(changed)
	}
	if snapshotOf(strings.Replace(fixture, "POST", "PUT", 1)) != op+" MISSING\n" {
		t.Fatal("missing operation")
	}
	for _, invalid := range []string{"<html>", "const apiSchema = [", "const apiSchema = [];", strings.Replace(fixture, "POST", "POST\":{},\"POST", 1)} {
		if _, err := snapshot([]byte(invalid), []string{op}); err == nil {
			t.Fatal("malformed input accepted")
		}
	}
}

func TestBaseline(t *testing.T) {
	data, err := os.ReadFile("baseline.txt")
	if err != nil {
		t.Fatal(err)
	}
	var recorded []string
	for line := range strings.Lines(string(data)) {
		parts := strings.SplitN(line, " ", 4)
		if len(parts) != 4 {
			t.Fatalf("missing or malformed contract: %s", line)
		}
		recorded = append(recorded, parts[0]+" "+parts[1])
	}
	want := strings.Split(strings.TrimSpace(operations), "\n")
	if !slices.IsSorted(want) || !slices.Equal(slices.Compact(recorded), want) {
		t.Fatal("keep operations sorted, unique and in sync with the baseline")
	}
}
