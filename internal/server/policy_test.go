package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type recorder struct {
	plan          policy.Plan
	reads, writes int
	stale, fail   bool
	applied       policy.Plan
	onRefresh     func()
}

func (r *recorder) Plan(context.Context) (policy.Plan, error) {
	r.reads++
	if r.reads == 2 && r.onRefresh != nil {
		r.onRefresh()
	}
	if r.stale && r.reads > 1 {
		r.plan.Steps[0].Effect = "different change"
	}
	return r.plan, nil
}

func (r *recorder) ApplyStep(_ context.Context, p policy.Plan, _ int) (string, error) {
	r.writes++
	r.applied = p
	if r.fail {
		return sampleTask, errors.New("secret upstream response")
	}
	return sampleTask, nil
}

func exampleChange() *recorder {
	return &recorder{plan: policy.Plan{
		VMID: 220, Node: "a", Pool: "lab", Digest: "secret-digest",
		Steps:    []policy.Step{{Action: "lxc_update", Effect: "reduce memory from 2048 to 1024 MiB"}},
		Before:   policy.Allocation{Cores: 2, Memory: 2048, Disks: []int{8}},
		After:    policy.Allocation{Cores: 2, Memory: 1024, Disks: []int{8, 4}},
		Storages: []string{"ssd", "data"}, Bridges: []string{"vmbr0"},
	}}
}

func TestPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		deny func(*config, *connection, *policy.Plan)
	}{
		{"readonly", func(c *config, _ *connection, _ *policy.Plan) { c.Mode = "readonly" }},
		{"disabled", func(c *config, _ *connection, _ *policy.Plan) { c.DisabledTools = []string{"lxc_update"} }},
		{"subaction", func(c *config, _ *connection, p *policy.Plan) {
			c.DisabledTools = []string{"lxc_power.start"}
			p.Steps = append(p.Steps, policy.Step{Action: "lxc_power.start", Effect: "start"})
		}},
		{"protected", func(_ *config, c *connection, _ *policy.Plan) { c.Protected = []int64{220} }},
		{"node", func(_ *config, c *connection, _ *policy.Plan) { c.Nodes = policy.Allowlist{} }},
		{"pool", func(_ *config, c *connection, _ *policy.Plan) { c.Pools = policy.Allowlist{"other"} }},
		{"storage", func(_ *config, c *connection, _ *policy.Plan) { c.Storages = policy.Allowlist{"ssd"} }},
		{"bridge", func(_ *config, c *connection, _ *policy.Plan) { c.Bridges = policy.Allowlist{} }},
		{"privilege", func(_ *config, _ *connection, p *policy.Plan) { p.After.Privileged = true }},
		{"cores", func(_ *config, c *connection, _ *policy.Plan) { c.Limits.Cores = 1 }},
		{"memory", func(_ *config, c *connection, _ *policy.Plan) { c.Limits.Memory = 512 }},
		{"disk total", func(_ *config, c *connection, _ *policy.Plan) { c.Limits.Disk = 11 }},
		{"unknown disk", func(_ *config, c *connection, p *policy.Plan) { c.Limits.Disk = 20; p.After.Disks = nil }},
		{"missing digest", func(_ *config, _ *connection, p *policy.Plan) { p.Digest = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			cfg := config{Mode: "full", Connections: map[string]connection{"lab": {}}}
			var c connection
			r := exampleChange()
			tc.deny(&cfg, &c, &r.plan)
			cfg.Connections["lab"] = c
			gate := writeGate{cfg: &cfg, audit: &buf}
			for _, preview := range []bool{false, true} {
				if _, _, err := (target{name: "lab", gate: &gate}).write(t.Context(), nil, r, writeOptions{DryRun: preview, Wait: new(false)}); err == nil {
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
			cfg := config{Mode: tc.mode, Connections: map[string]connection{"lab": {}}}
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
				input, returnResult, err := (target{name: "lab", gate: &gate}).write(ctx, req, r, writeOptions{DryRun: tc.preview, Wait: new(false)})
				if tc.preview && (!returnResult.Approval || len(returnResult.Steps) != 1) {
					t.Error("missing preview details")
				}
				if input == nil || input.IsError {
					close(done)
				}
				return input, returnResult, err
			})
			client := testSession(t, srv, opts, sessionOpts)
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
	stamp, err := snapshot(nil, "lab", plan)
	if err != nil {
		t.Fatal(err)
	}
	other, err := snapshot(nil, "other", plan)
	if err != nil {
		t.Fatal(err)
	}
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
	if required, err := cfg.authorize("lab", exampleChange().plan); err != nil || !required {
		t.Fatalf("configured approval ignored: %v", err)
	}
	client := connect(t, cfg)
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
	for _, change := range []string{"digest", "policy", "cancel", "connection", "removed", "during audit"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := config{Mode: "full", Connections: map[string]connection{"lab": {}}}
			dst := target{name: "lab", gate: &writeGate{cfg: &cfg, audit: new(bytes.Buffer)}}
			op := exampleChange()
			op.onRefresh = func() {
				switch change {
				case "connection":
					cfg.Connections["lab"] = connection{Scope: policy.Scope{Protected: []int64{220}}}
				case "removed":
					delete(cfg.Connections, "lab")
				case "during audit":
					dst.gate.audit = auditFunc(func(b []byte) (int, error) { cancel(); return len(b), nil })
				case "digest":
					op.plan.Digest = "changed"
				case "policy":
					cfg.DisabledTools = []string{"lxc_update"}
				case "cancel":
					cancel()
				}
			}
			if _, _, err := dst.write(ctx, nil, op, writeOptions{Wait: new(false)}); err == nil || op.writes != 0 {
				t.Fatal("write allowed after change")
			}
		})
	}
}

type auditFunc func([]byte) (int, error)

func (f auditFunc) Write(b []byte) (int, error) { return f(b) }

func TestAuditFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failAt int
		status string
	}{
		{"before submission", 1, ""},
		{"after submission", 2, "running"},
		{"uncertain outcome", 2, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config{Mode: "full", Connections: map[string]connection{"lab": {}}}
			events := 0
			audit := auditFunc(func(b []byte) (int, error) {
				events++
				if events >= tc.failAt {
					return 0, errors.New("private audit failure")
				}
				return len(b), nil
			})
			dst := target{name: "lab", gate: &writeGate{cfg: &cfg, audit: audit}}
			op := exampleChange()
			op.fail = tc.status == "unknown"
			srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			mcp.AddTool(srv, &mcp.Tool{Name: "probe"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, writeResult, error) {
				return dst.write(ctx, req, op, writeOptions{Wait: new(false)})
			})
			client := testSession(t, srv, nil, nil)
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "probe", Arguments: struct{}{}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.failAt == 1 {
				if !result.IsError || op.writes != 0 {
					t.Fatal("failed audit allowed write")
				}
				return
			}
			raw, err := json.Marshal(result.StructuredContent)
			var got writeResult
			if err != nil || json.Unmarshal(raw, &got) != nil || result.IsError != op.fail || op.writes != 1 || got.TaskID != sampleTask || got.Status != tc.status || !slices.Contains(got.Warnings, "cannot record audit event") || strings.Contains(string(raw), "secret") {
				t.Fatalf("missing recovery details: %s", raw)
			}
		})
	}
}

func (*recorder) VerifyStep(context.Context, policy.Plan, int, *writeResult) error { return nil }

type twoStepChange struct{ *recorder }

func (op twoStepChange) ApplyStep(_ context.Context, _ policy.Plan, i int) (string, error) {
	op.writes++
	if i == 1 {
		return "", errors.New("submission failed")
	}
	return "", nil
}

func TestStepAudit(t *testing.T) {
	for _, fail := range []bool{false, true} {
		var log bytes.Buffer
		cfg := config{Mode: "full", Connections: map[string]connection{"lab": {}}}
		dst := target{name: "lab", gate: &writeGate{cfg: &cfg, audit: auditFunc(func(b []byte) (int, error) {
			if fail && bytes.Contains(b, []byte(`"step":2`)) {
				return 0, errors.New("private")
			}
			return log.Write(b)
		})}}
		op := twoStepChange{exampleChange()}
		op.plan.Steps = append(op.plan.Steps, policy.Step{Action: "lxc_power.start", Effect: "start"})
		result, out, err := dst.write(t.Context(), nil, op, writeOptions{})
		if err != nil || !result.IsError || out.Status != "partial" {
			t.Fatalf("expected partial: %+v %v", out, err)
		}
		if fail {
			if out.Code != "step_not_started" || op.writes != 1 || !slices.Contains(out.Warnings, "cannot record audit event") {
				t.Fatal("missing audit failure or extra write")
			}
			continue
		}
		var events []string
		dec := json.NewDecoder(&log)
		for dec.More() {
			var event struct {
				Step             int
				Action, Decision string
			}
			if err := dec.Decode(&event); err != nil {
				t.Fatal(err)
			}
			events = append(events, fmt.Sprintf("%d %s %s", event.Step, event.Action, event.Decision))
		}
		if !slices.Equal(events, []string{"1 lxc_update authorized", "1 lxc_update completed", "2 lxc_power.start authorized", "2 lxc_power.start partial"}) {
			t.Fatal(events)
		}
	}
}
