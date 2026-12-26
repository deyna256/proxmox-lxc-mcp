package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type recorder struct {
	plan          changePlan
	reads, writes int
	stale, fail   bool
	applied       changePlan
	onRefresh     func()
}

func (r *recorder) Plan(context.Context) (changePlan, error) {
	r.reads++
	if r.reads == 2 && r.onRefresh != nil {
		r.onRefresh()
	}
	if r.stale && r.reads > 1 {
		r.plan.Steps[0].Effect = "different change"
	}
	return r.plan, nil
}

func (r *recorder) Apply(_ context.Context, p changePlan) (string, error) {
	r.writes++
	r.applied = p
	if r.fail {
		return "", errors.New("secret upstream response")
	}
	return "UPID:node:task", nil
}

func exampleChange() *recorder {
	return &recorder{plan: changePlan{
		VMID: 220, Node: "a", Pool: "lab", Digest: "secret-digest",
		Steps:    []step{{"lxc_update", "reduce memory from 2048 to 1024 MiB"}},
		Before:   allocation{Cores: 2, Memory: 2048, Disks: []int{8}},
		After:    allocation{Cores: 2, Memory: 1024, Disks: []int{8, 4}},
		Storages: []string{"ssd", "data"}, Bridges: []string{"vmbr0"},
	}}
}

func TestPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		deny func(*config, *connection, *changePlan)
	}{
		{"readonly", func(c *config, _ *connection, _ *changePlan) { c.Mode = "readonly" }},
		{"disabled", func(c *config, _ *connection, _ *changePlan) { c.DisabledTools = []string{"lxc_update"} }},
		{"subaction", func(c *config, _ *connection, p *changePlan) {
			c.DisabledTools = []string{"lxc_power.start"}
			p.Steps = append(p.Steps, step{"lxc_power.start", "start"})
		}},
		{"protected", func(_ *config, c *connection, _ *changePlan) { c.Protected = []int64{220} }},
		{"node", func(_ *config, c *connection, _ *changePlan) { c.Nodes = allowlist{} }},
		{"pool", func(_ *config, c *connection, _ *changePlan) { c.Pools = allowlist{"other"} }},
		{"storage", func(_ *config, c *connection, _ *changePlan) { c.Storages = allowlist{"ssd"} }},
		{"bridge", func(_ *config, c *connection, _ *changePlan) { c.Bridges = allowlist{} }},
		{"privilege", func(_ *config, _ *connection, p *changePlan) { p.After.Privileged = true }},
		{"cores", func(_ *config, c *connection, _ *changePlan) { c.Limits.Cores = 1 }},
		{"memory", func(_ *config, c *connection, _ *changePlan) { c.Limits.Memory = 512 }},
		{"disk total", func(_ *config, c *connection, _ *changePlan) { c.Limits.Disk = 11 }},
		{"unknown disk", func(_ *config, c *connection, p *changePlan) { c.Limits.Disk = 20; p.After.Disks = nil }},
		{"missing digest", func(_ *config, _ *connection, p *changePlan) { p.Digest = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			cfg := config{Mode: "full"}
			var c connection
			r := exampleChange()
			tc.deny(&cfg, &c, &r.plan)
			gate := writeGate{cfg: &cfg, audit: &buf}
			for _, preview := range []bool{false, true} {
				if _, _, err := (target{name: "lab", policy: c, gate: &gate}).write(t.Context(), nil, r, preview); err == nil {
					t.Fatal("expected denial")
				}
			}
			if r.writes != 0 || !strings.Contains(buf.String(), "denied") || strings.Contains(buf.String(), "secret") {
				t.Fatalf("writes=%d audit=%s", r.writes, &buf)
			}
		})
	}
}

func TestApproval(t *testing.T) {
	for _, tc := range []struct {
		name, mode, answer   string
		preview, stale, fail bool
		want                 string
	}{
		{name: "preview", mode: "safe", preview: true, want: "preview"},
		{name: "unsupported", mode: "safe", want: "denied"},
		{name: "decline", mode: "safe", answer: "decline", want: "denied"},
		{name: "cancel", mode: "safe", answer: "cancel", want: "denied"},
		{name: "unchecked", mode: "safe", answer: "unchecked", want: "denied"},
		{name: "changed", mode: "safe", answer: "accept", stale: true, want: "denied"},
		{name: "legacy", mode: "safe", answer: "accept", want: "running"},
		{name: "approved", mode: "safe", answer: "accept", want: "running"},
		{name: "full", mode: "full", want: "running"},
		{name: "failed", mode: "full", fail: true, want: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			cfg := config{Mode: tc.mode}
			gate := writeGate{cfg: &cfg, audit: &buf}
			r := exampleChange()
			r.stale, r.fail = tc.stale, tc.fail
			opts := &mcp.ClientOptions{}
			sessionOpts := &mcp.ClientSessionOptions{}
			if tc.name == "legacy" {
				sessionOpts.ProtocolVersion = "2025-11-25"
			}
			if tc.answer != "" || tc.preview {
				opts.ElicitationHandler = func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					if tc.preview || !strings.Contains(req.Params.Message, "220") || !strings.Contains(req.Params.Message, "1024 MiB") || strings.Contains(req.Params.Message, "secret") {
						t.Errorf("unexpected prompt: %s", req.Params.Message)
					}
					if tc.answer == "unchecked" || tc.answer == "accept" {
						return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": tc.answer == "accept"}}, nil
					}
					return &mcp.ElicitResult{Action: tc.answer}, nil
				}
			}
			srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			done := make(chan struct{})
			mcp.AddTool(srv, &mcp.Tool{Name: "probe"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, writeResult, error) {
				input, returnResult, err := (target{name: "lab", gate: &gate}).write(ctx, req, r, tc.preview)
				if tc.preview && (!returnResult.Approval || len(returnResult.Steps) != 1) {
					t.Error("missing preview details")
				}
				if input == nil {
					close(done)
				}
				return input, returnResult, err
			})
			a, b := mcp.NewInMemoryTransports()
			if _, err := srv.Connect(t.Context(), a, nil); err != nil {
				t.Fatal(err)
			}
			client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, opts).Connect(t.Context(), b, sessionOpts)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "probe", Arguments: struct{}{}})
			if err != nil {
				t.Fatal(err)
			}
			<-done
			expectedError := tc.want == "denied" || tc.want == "unknown"
			if result.IsError != expectedError || !strings.Contains(buf.String(), `"decision":"`+tc.want+`"`) || strings.Contains(buf.String(), "secret") {
				t.Fatalf("isError=%v audit=%s", result.IsError, &buf)
			}
			if tc.want == "running" || tc.want == "unknown" {
				if r.writes != 1 || r.applied.Digest != "secret-digest" {
					t.Fatalf("writes=%d digest forwarding failed", r.writes)
				}
			} else if r.writes != 0 {
				t.Fatal("unexpected write")
			}
		})
	}
}

func TestOneUseApproval(t *testing.T) {
	var a approvals
	session := new(mcp.ServerSession)
	plan := exampleChange().plan
	stamp := snapshot(nil, "lab", plan)
	other := snapshot(nil, "other", plan)
	for _, tc := range []struct {
		session *mcp.ServerSession
		stamp   [32]byte
		accept  bool
	}{{session, stamp, true}, {session, other, false}, {new(mcp.ServerSession), stamp, false}} {
		key, err := a.exchange("", session, stamp)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.exchange(key, tc.session, tc.stamp); (err == nil) != tc.accept {
			t.Fatalf("approval mismatch: %v", err)
		}
		if _, err := a.exchange(key, session, stamp); err == nil {
			t.Fatal("replayed approval accepted")
		}
	}
}

func TestWriteConfiguration(t *testing.T) {
	const example = `mode: full
disabled_tools: [lxc_list, lxc_power.stop]
confirm_actions: [lxc_update]
audit:
  destination: stderr
connections:
  lab:
    url: https://pve.example
    token: user@pve!test=secret
    protected_vmids: [100, 101]
    allow_privileged: false
    limits: {max_cores: 2, max_memory: 1024, max_disk: 12}
`
	cfg, err := loadConfig(configFile(t, example))
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Connections["lab"]
	if required, err := cfg.authorize(c, exampleChange().plan); err != nil || !required {
		t.Fatalf("configured approval ignored: %v", err)
	}
	srv, cleanup, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	a, b := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(t.Context(), a, nil); err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tools, err := client.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 2 {
		t.Fatalf("disabled tool discovery: %v", err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "lxc_list" {
			t.Fatal("disabled tool advertised")
		}
	}
	if result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_list", Arguments: struct{}{}}); err == nil && !result.IsError {
		t.Fatal("direct disabled call accepted")
	}
	for _, bad := range []string{
		strings.Replace(example, "max_cores: 2", "max_cores: 0", 1),
		strings.Replace(example, "[100, 101]", "[100.5]", 1),
		strings.Replace(example, "lxc_power.stop", "lxc_power.invalid", 1),
		strings.Replace(example, "false", "yes", 1),
		strings.Replace(example, "lxc_update", "lxc_list", 1),
	} {
		if _, err := loadConfig(configFile(t, bad)); err == nil {
			t.Error("invalid write policy accepted")
		}
	}
}

func TestRecheckBeforeWrite(t *testing.T) {
	for _, change := range []string{"digest", "policy", "cancel"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := config{Mode: "full"}
			dst := target{name: "lab", gate: &writeGate{cfg: &cfg, audit: new(bytes.Buffer)}}
			op := exampleChange()
			op.onRefresh = func() {
				switch change {
				case "digest":
					op.plan.Digest = "changed"
				case "policy":
					cfg.DisabledTools = []string{"lxc_update"}
				case "cancel":
					cancel()
				}
			}
			if _, _, err := dst.write(ctx, nil, op, false); err == nil || op.writes != 0 {
				t.Fatal("write allowed after change")
			}
		})
	}
}
