package proxmox

import (
	"slices"
	"testing"
)

func TestStores(t *testing.T) {
	n := Node{Storages: []Storage{
		{Name: "small", Content: []string{"rootdir"}, Available: 1},
		{Name: "images", Content: []string{"vztmpl"}, Available: 3},
		{Name: "both", Content: []string{"rootdir", "vztmpl"}, Available: 2},
	}}
	for _, tc := range []struct {
		kind, name string
		bytes      int64
		want       []string
	}{
		{"rootdir", "", 2, []string{"both"}},
		{"vztmpl", "", 0, []string{"images", "both"}},
		{"vztmpl", "both", 2, []string{"both"}},
		{"rootdir", "images", 1, nil},
		{"rootdir", "small", 2, nil},
	} {
		if got := n.Stores(tc.kind, tc.name, tc.bytes); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}

func TestFits(t *testing.T) {
	n := Node{Cores: 2, Memory: 2 << 30}
	if n.Fits(1, 1) {
		t.Fatal("accepted unknown memory usage")
	}
	n.Used = new(int64(1 << 30))
	if !n.Fits(2, 1024) || n.Fits(3, 1024) || n.Fits(1, 1025) {
		t.Fatal("capacity boundary mismatch")
	}
}

func TestRefreshWithEmptyScope(t *testing.T) {
	n := Node{Storages: []Storage{{Name: "ssd"}}, Bridges: []string{"vmbr0"}}
	n.Capabilities.RootFS, n.Capabilities.Templates = true, true
	if err := n.InspectStorage(t.Context(), nil, []string{}); err != nil {
		t.Fatal(err)
	}
	if err := n.InspectBridges(t.Context(), nil, []string{}); err != nil {
		t.Fatal(err)
	}
	if n.Storages == nil || len(n.Storages) != 0 || n.Bridges == nil || len(n.Bridges) != 0 || n.Capabilities.RootFS || n.Capabilities.Templates {
		t.Fatalf("expected empty resources after refresh: %+v", n)
	}
}
