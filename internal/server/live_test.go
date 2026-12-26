//go:build live

package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/cluster"
	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/pools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Only a dedicated token, empty test pool and two explicitly reserved IDs.
// The independent client reads PVE directly and owns cleanup even on Fatal.
type liveRun struct {
	t          *testing.T
	ctx        context.Context
	mcp        *testClient
	api        nodes.Service
	ids        cluster.Service
	node, pool string
}

func TestLive(t *testing.T) {
	if os.Getenv("LIVE_CONFIRM") != "disposable" {
		t.Fatal("requires LIVE_CONFIRM=disposable and a dedicated test pool")
	}
	node, storage, pool := os.Getenv("LIVE_NODE"), os.Getenv("LIVE_STORAGE"), os.Getenv("LIVE_POOL")
	first, err := strconv.Atoi(os.Getenv("LIVE_VMID"))
	if err != nil || first < 100 || first >= 999999999 || !strings.HasPrefix(pool, "mcp-") || node == "" || storage == "" {
		t.Fatal("invalid live test settings")
	}
	cfg, err := loadConfig("")
	if err != nil || len(cfg.Connections) != 1 {
		t.Fatal("set PROXMOX_URL and PROXMOX_TOKEN")
	}
	c := cfg.Connections["default"]
	c.CAFile = os.Getenv("PROXMOX_CA_FILE")
	c.Nodes, c.Storages, c.Pools, c.Bridges = policy.Allowlist{node}, policy.Allowlist{storage}, policy.Allowlist{pool}, policy.Allowlist{}
	c.Limits = policy.Limits{Cores: 2, Memory: 1024, Disk: 4}
	cfg.Connections["default"] = c
	cfg.Mode = "full"
	cfg.Audit.Destination = os.DevNull
	if err := cfg.validate(); err != nil {
		t.Fatal("invalid live configuration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	client, err := openClient(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	r := liveRun{t, ctx, connect(t, cfg), nodes.New(client), cluster.New(client), node, pool}
	versions, err := r.api.ListAptVersions(ctx, node)
	if err != nil {
		t.Fatal("cannot read node package versions")
	}
	var storageVersion string
	for _, row := range *versions {
		var pkg struct{ Package, Version string }
		if json.Unmarshal(row, &pkg) == nil && pkg.Package == "libpve-storage-perl" {
			storageVersion = pkg.Version
		}
	}
	var info inventory
	r.call("cluster_info", map[string]any{}, &info, "")
	if len(info.Nodes) != 1 || len(info.Pools) != 1 || info.Pools[0] != pool || storageVersion == "" {
		t.Fatal("expected one test node, one test pool and storage package version")
	}
	if len(info.Nodes[0].Storages) != 1 || info.Nodes[0].Storages[0].Name != storage {
		t.Fatal("expected one test storage")
	}
	t.Logf("PVE %s, libpve-storage-perl %s, %s", info.Nodes[0].Version, storageVersion, info.Nodes[0].Storages[0].Type)
	checkEmpty := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		state, err := pools.New(client).GetPools(ctx, pool, nil)
		if err != nil || state.Members == nil || len(state.Members) != 0 {
			t.Fatal("cannot verify empty test pool")
		}
	}
	checkEmpty()
	t.Cleanup(checkEmpty)
	backend := target{name: "default", client: client, gate: &writeGate{cfg: &cfg, audit: io.Discard}}
	var list containerPage
	r.call("lxc_list", map[string]any{}, &list, "")
	if len(list.Items) != 0 {
		t.Fatal("test pool is not empty")
	}
	if !r.free(ctx, first) || !r.free(ctx, first+1) {
		t.Fatal("both test VMIDs must be free")
	}
	prefix := "mcp-" + strings.ToLower(rand.Text()[:10])
	// Deliberately duplicate the hostname to exercise exact-name ambiguity.
	base, clone := prefix, prefix
	create := map[string]any{"vmid": first, "hostname": base, "os": "debian-13", "disk": 2, "networks": []any{}, "auto_download": false, "start": false, "dry_run": true}
	t.Cleanup(func() { r.cleanup(first, base) })
	preview := r.write("lxc_create", create, "preview")
	if preview.ID != int64(first) || preview.Node != node || len(preview.Steps) != 1 || preview.Steps[0].Action != "lxc_create" ||
		!strings.Contains(preview.Steps[0].Effect, storage+":vztmpl/debian-13") || !strings.Contains(preview.Steps[0].Effect, strconv.Quote(pool)) {
		t.Fatal("unexpected preview placement or image")
	}
	if !r.free(ctx, first) {
		t.Fatal("preview consumed an ID")
	}
	t.Log("discovery and preview verified")
	delete(create, "dry_run")
	create["wait"] = false
	out := r.write("lxc_create", create, "running")
	// Expire the wait after submission, independent of host speed.
	expired, stop := context.WithTimeout(ctx, 0)
	defer stop()
	if backend.waitTask(expired, node, out.TaskID).Status != "running" {
		t.Fatal("lost task on timeout")
	}
	// PVE adds the guest to its pool near the end of creation. Until then
	// a pool-scoped task_get must refuse to disclose that guest.
	r.awaitStopped(ctx, first, base, false)
	r.waitTask(out)
	// Verify the same settings a synchronous create would check before start.
	var settings creation
	settings.target = backend
	raw, err := json.Marshal(create)
	if err != nil || json.Unmarshal(raw, &settings.args) != nil {
		t.Fatal("cannot read create settings")
	}
	settings.settings, err = settings.args.resolve(&cfg, c)
	settings.settings.Storage = storage
	if err != nil || settings.VerifyStep(ctx, policy.Plan{Node: node, VMID: int64(first), Pool: pool, Steps: preview.Steps}, 0, &out) != nil {
		t.Fatal("production create verification failed")
	}
	r.check(first, base, 512, "2G")
	t.Log("timed out after submission, recovered through task_get")
	r.write("lxc_template", map[string]any{"action": "convert", "id": first, "timeout": 120}, "completed")
	r.awaitStopped(ctx, first, base, true)
	args := createArgs{
		VMID: new(int64(first + 1)), Hostname: clone, Template: strconv.Itoa(first),
		Memory: new(768), Start: new(false),
	}
	op := &failCloneCheck{creation: &creation{target: backend, args: args}}
	t.Cleanup(func() { r.cleanup(first+1, clone) })
	failure, out, err := backend.write(ctx, nil, op, writeOptions{Timeout: new(120)})
	if err != nil {
		t.Fatal("clone plan rejected")
	}
	t.Logf("clone readback attempts: %d", op.reads)
	if !op.verified {
		t.Fatalf("clone readback failed before injection: %v", op.lastErr)
	}
	if failure == nil || !failure.IsError || out.Status != "partial" || out.Code != "verification_failed" ||
		len(out.RemainingSteps) != 1 || out.RemainingSteps[0] != "lxc_update" {
		t.Fatalf("expected partial clone with a pending update, got %s (%s)", out.Status, out.Code)
	}
	r.waitTask(out)
	r.check(first+1, clone, 512, "2G")
	r.awaitStopped(ctx, first+1, clone, false)
	r.call("lxc_update", map[string]any{"name": clone, "memory": 640}, nil, fmt.Sprintf("ambiguous container, select an id or node: %d on %s, %d on %s", first, node, first+1, node))
	r.check(first, base, 512, "2G")
	r.check(first+1, clone, 512, "2G")
	t.Log("ambiguous name rejected, neither guest changed")
	t.Log("clone completed independently, poll did not apply remaining update")
	r.call("lxc_update", map[string]any{"id": first + 1, "memory": 2048}, nil, "resulting memory unknown or over limit")
	r.check(first+1, clone, 512, "2G")
	r.write("lxc_update", map[string]any{"id": first + 1, "memory": 768}, "completed")
	r.check(first+1, clone, 768, "2G")
	r.write("lxc_disk", map[string]any{"action": "resize", "id": first + 1, "disk": "rootfs", "size": 3, "timeout": 120}, "completed")
	r.check(first+1, clone, 768, "3G")
	t.Log("denial, memory update and disk growth verified")
	for _, tool := range []string{"lxc_snapshot", "lxc_network", "lxc_disk"} {
		r.call(tool, map[string]any{"id": first + 1, "action": "list"}, nil, "")
	}
	r.write("lxc_power", map[string]any{"id": first + 1, "action": "start", "dry_run": true}, "preview")
	r.write("lxc_delete", map[string]any{"id": first + 1, "dry_run": true}, "preview")
	if !r.stopped(ctx, first+1, clone, false) {
		t.Fatal("preview affected the clone")
	}
	t.Log("snapshot, network and disk lists plus power and delete previews verified")
}

// Fail only after the actual clone has passed its ordinary readback.
type failCloneCheck struct {
	*creation
	verified bool
	lastErr  error
	reads    int
}

func (op *failCloneCheck) VerifyStep(ctx context.Context, p policy.Plan, i int, out *writeResult) error {
	op.reads++
	if err := op.creation.VerifyStep(ctx, p, i, out); err != nil {
		op.lastErr = err
		return err
	}
	op.verified = true
	return errors.New("injected post-clone verification failure")
}

func (r liveRun) call(tool string, args map[string]any, dst any, wantError string) {
	r.t.Helper()
	result, err := r.mcp.CallTool(r.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		r.t.Fatalf("%s transport failure", tool)
	}
	if result.IsError != (wantError != "") {
		r.t.Fatalf("%s unexpected error state", tool)
	}
	if wantError != "" {
		if len(result.Content) != 1 {
			r.t.Fatal("missing policy error")
		}
		msg, ok := result.Content[0].(*mcp.TextContent)
		if !ok || msg.Text != wantError {
			r.t.Fatal("incorrect denial reason")
		}
	}
	if dst != nil {
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil || json.Unmarshal(raw, dst) != nil {
			r.t.Fatalf("%s invalid structured result", tool)
		}
	}
}

func (r liveRun) write(tool string, args map[string]any, status string) writeResult {
	r.t.Helper()
	var result writeResult
	r.call(tool, args, &result, "")
	if result.Status != status {
		r.t.Fatalf("%s expected %s, got %s", tool, status, result.Status)
	}
	return result
}

func (r liveRun) free(ctx context.Context, id int) bool {
	raw, err := r.ids.ListNextid(ctx, &cluster.ListNextidParams{Vmid: new(int64(id))})
	var result json.Number
	return err == nil && raw != nil && json.Unmarshal(*raw, &result) == nil && result.String() == strconv.Itoa(id)
}

func (r liveRun) waitTask(out writeResult) {
	for r.ctx.Err() == nil {
		var result taskResult
		r.call("task_get", map[string]any{"connection": out.Connection, "node": out.Node, "task_id": out.TaskID}, &result, "")
		if result.Status == "completed" {
			return
		}
		if result.Status != "running" {
			r.t.Fatal("task did not complete successfully")
		}
		time.Sleep(time.Second)
	}
	r.t.Fatal("task timeout")
}

func (r liveRun) check(id int, name string, memory int64, size string) {
	r.t.Helper()
	cfg, err := r.api.ListLxcConfig(r.ctx, r.node, strconv.Itoa(id), &nodes.ListLxcConfigParams{Current: new(true)})
	if err != nil || cfg.Hostname == nil || *cfg.Hostname != name || cfg.Ostype == nil || *cfg.Ostype != "debian" ||
		cfg.Memory == nil || cfg.Memory.Int() != memory || cfg.Rootfs == nil || property(*cfg.Rootfs, "size") != size {
		r.t.Fatalf("independent state mismatch for test ID %d", id)
	}
}

// The guest config and cluster inventory can update at different times.
func (r liveRun) stopped(ctx context.Context, id int, name string, template bool) bool {
	key := strconv.Itoa(id)
	cfg, err := r.api.ListLxcConfig(ctx, r.node, key, &nodes.ListLxcConfigParams{Current: new(true)})
	if err != nil || cfg.Hostname == nil || *cfg.Hostname != name || cfg.Lock != nil || template && (cfg.Template == nil || !cfg.Template.Bool()) {
		return false
	}
	rows, err := r.ids.ListResources(ctx, &cluster.ListResourcesParams{Type: new("vm")})
	if err != nil {
		return false
	}
	for _, row := range *rows {
		var item struct {
			ID, Node, Pool, Status, Name string
			Template                     int
		}
		if json.Unmarshal(row, &item) == nil && item.ID == "lxc/"+key && item.Node == r.node && item.Pool == r.pool && item.Status == "stopped" {
			return item.Name == name && (!template || item.Template == 1)
		}
	}
	return false
}

func (r liveRun) awaitStopped(ctx context.Context, id int, name string, template bool) {
	for ctx.Err() == nil {
		if r.stopped(ctx, id, name, template) {
			return
		}
		time.Sleep(time.Second)
	}
	r.t.Fatal("guest configuration and inventory did not converge")
}

func (r liveRun) cleanup(id int, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// A free VMID can have an accepted write in flight. Wait for ownership
	// evidence or report uncertainty without deleting anything.
	for ctx.Err() == nil && !r.stopped(ctx, id, name, false) {
		time.Sleep(time.Second)
	}
	if ctx.Err() == nil {
		if _, err := r.api.DeleteLxc(ctx, r.node, strconv.Itoa(id), nil); err == nil {
			for ctx.Err() == nil {
				if r.free(ctx, id) {
					r.t.Logf("removed test VMID %d", id)
					return
				}
				time.Sleep(time.Second)
			}
		}
	}
	r.t.Errorf("cleanup not verified for test VMID %d, inspect manually", id)
}
