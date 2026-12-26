package policy

import "testing"

func TestAuthorization(t *testing.T) {
	plan := Plan{VMID: 220, Node: "a", Digest: "digest",
		Steps:  []Step{{Action: "lxc_update", Effect: "reduce memory"}},
		Before: Allocation{Memory: 1024}, After: Allocation{Memory: 512}}
	for _, tc := range []struct {
		mode            string
		scope           Scope
		confirm, denied bool
	}{
		{"safe", Scope{}, true, false},
		{"full", Scope{}, false, false},
		{"readonly", Scope{}, false, true},
		{"full", Scope{Nodes: Allowlist{}}, false, true},
		{"full", Scope{Limits: Limits{Memory: 256}}, false, true},
	} {
		required, err := (Rules{Mode: tc.mode}).Authorize(tc.scope, plan)
		if required != tc.confirm || (err != nil) != tc.denied {
			t.Errorf("%+v: required=%v err=%v", tc, required, err)
		}
	}
}

func TestAllowlist(t *testing.T) {
	for _, tc := range []struct {
		list              Allowlist
		denyAll, allowPVE bool
	}{
		{nil, false, true},
		{Allowlist{}, true, false},
		{Allowlist{"pve"}, false, true},
		{Allowlist{"other"}, false, false},
	} {
		if tc.list.DeniesAll() != tc.denyAll || tc.list.Allows("pve") != tc.allowPVE {
			t.Errorf("unexpected access for %#v", tc.list)
		}
	}
}

func TestIntersect(t *testing.T) {
	var unrestricted Allowlist
	one := Allowlist{"a"}
	for _, tc := range []struct {
		left, right             Allowlist
		denyAll, allowA, allowB bool
	}{
		{unrestricted, unrestricted, false, true, true},
		{unrestricted, one, false, true, false},
		{one, unrestricted, false, true, false},
		{one, Allowlist{"b"}, true, false, false},
		{Allowlist{}, unrestricted, true, false, false},
	} {
		got := tc.left.Intersect(tc.right)
		if got.DeniesAll() != tc.denyAll || got.Allows("a") != tc.allowA || got.Allows("b") != tc.allowB {
			t.Errorf("%#v intersect %#v = %#v", tc.left, tc.right, got)
		}
	}
}
