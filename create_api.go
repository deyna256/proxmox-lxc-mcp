package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/cluster"
	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
)

func (op target) freeID(ctx context.Context, requested *int64) (int64, error) {
	raw, err := cluster.New(op.client).ListNextid(ctx, &cluster.ListNextidParams{Vmid: requested})
	var num json.Number
	if err != nil || raw == nil || json.Unmarshal(*raw, &num) != nil {
		return 0, errors.New("cannot confirm a free VMID, check the requested ID and cluster access")
	}
	id, err := num.Int64()
	if err != nil || id < 100 || id > 999999999 || requested != nil && *requested != id {
		return 0, errors.New("invalid or conflicting VMID")
	}
	return id, nil
}

var imageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]*\.tar\.(gz|xz|zst)$`)
var osAlias = regexp.MustCompile(`^[a-z][a-z0-9]*-[0-9]+(\.[0-9]+)?$`)

func matchesImage(want, file string) bool {
	return imageName.MatchString(file) && (file == want || osAlias.MatchString(want) && strings.HasPrefix(file, want+"-standard_") && strings.Contains(file, "_amd64.tar."))
}

func (op *creation) localImages(ctx context.Context, node, storage, want string) ([]string, error) {
	rows, err := nodes.New(op.client).ListStorageContent(ctx, node, storage, &nodes.ListStorageContentParams{Content: new("vztmpl")})
	if err != nil {
		return nil, errors.New("cannot list local images")
	}
	var found []string
	for _, row := range *rows {
		var entry struct{ Volid string }
		if json.Unmarshal(row, &entry) != nil || entry.Volid == "" {
			return nil, errors.New("invalid local image response")
		}
		file, ok := strings.CutPrefix(entry.Volid, storage+":vztmpl/")
		if ok && matchesImage(want, file) {
			found = append(found, entry.Volid)
		}
	}
	return found, nil
}

func (op *creation) catalogueImage(ctx context.Context, n nodeInfo) (string, error) {
	r := op.settings
	rows, err := nodes.New(op.client).ListAplinfo(ctx, n.Name)
	if err != nil {
		return "", errors.New("cannot read the Proxmox appliance catalogue")
	}
	var image string
	for _, row := range *rows {
		var item struct {
			Template, Type, Source string
			Size                   json.Number
		}
		if json.Unmarshal(row, &item) != nil {
			return "", errors.New("invalid catalogue entry")
		}
		if item.Source != "http://download.proxmox.com/images" && item.Source != "https://download.proxmox.com/images" {
			continue
		}
		if (item.Type != "lxc" && item.Type != "openvz") || !matchesImage(r.OS, item.Template) {
			continue
		}
		if image != "" {
			return "", errors.New("multiple catalogue matches, select one archive")
		}
		// Proxmox's catalogue commonly omits size. Require free space now
		// and recheck root storage after the download.
		size := int64(1)
		if item.Size != "" {
			size, err = item.Size.Int64()
			if err != nil || size <= 0 {
				return "", errors.New("invalid image size")
			}
		}
		if r.Storage == r.TemplateStorage {
			size += int64(r.Disk) << 30
		}
		if size < 0 || len(stores(n, "vztmpl", r.TemplateStorage, size)) == 0 {
			return "", errors.New("insufficient space for image and disk")
		}
		image = r.TemplateStorage + ":vztmpl/" + item.Template
	}
	if image == "" {
		return "", errors.New("no matching image in Proxmox catalogue")
	}
	return image, nil
}

func (op *creation) ApplyStep(ctx context.Context, p changePlan, i int) (string, error) {
	api := nodes.New(op.client)
	r := op.settings
	var raw *json.RawMessage
	var err error
	var kind string
	id := strconv.FormatInt(p.VMID, 10)
	switch p.Steps[i].Action {
	case "lxc_template.download":
		kind = "download"
		id = strings.TrimPrefix(op.image, r.TemplateStorage+":vztmpl/")
		raw, err = api.CreateAplinfo(ctx, p.Node, &nodes.CreateAplinfoParams{Storage: r.TemplateStorage, Template: id})
	case "lxc_create":
		if op.clone != nil {
			kind = "vzclone"
			id = strconv.FormatInt(op.clone.source, 10)
			raw, err = api.CreateLxcClone(ctx, p.Node, id, &op.clone.params)
			break
		}
		kind = "vzcreate"
		params := nodes.CreateLxcParams{
			Vmid: p.VMID, Hostname: &op.args.Hostname, Ostemplate: op.image,
			Rootfs: new(r.Storage + ":" + strconv.Itoa(r.Disk)), Net: op.network,
			Memory: new(int64(r.Memory)), Cores: new(int64(r.Cores)), Swap: new(int64(*r.Swap)),
			Onboot: r.Onboot, Unprivileged: r.Unprivileged,
		}
		if r.Pool != "" {
			params.Pool = &r.Pool
		}
		if len(op.args.Keys) > 0 {
			params.SshPublicKeys = new(strings.Join(op.args.Keys, "\n"))
		}
		raw, err = api.CreateLxc(ctx, p.Node, &params)
	case "lxc_update":
		op.clone.update.Digest = &op.clone.digest
		return "", api.UpdateLxcConfig(ctx, p.Node, id, &op.clone.update)
	case "lxc_disk.resize":
		return op.resize(ctx, p.Node, id, "rootfs", r.Disk, op.clone.digest)
	case "lxc_power.start":
		return op.start(ctx, p.Node, id)
	default:
		return "", errors.New("unexpected creation step")
	}
	return op.taskResponse(p.Node, kind, id, raw, err)
}

func (t target) start(ctx context.Context, node, id string) (string, error) {
	raw, err := nodes.New(t.client).CreateLxcStatusStart(ctx, node, id, nil)
	return t.taskResponse(node, "vzstart", id, raw, err)
}

func (t target) taskResponse(node, kind, id string, raw *json.RawMessage, err error) (string, error) {
	if err != nil || raw == nil {
		return "", errors.New("no task response")
	}
	var task string
	if json.Unmarshal(*raw, &task) != nil {
		return "", errors.New("invalid task response")
	}
	ref, err := t.taskRef(node, task)
	if err != nil || ref.kind != kind || ref.id != id {
		return "", errTaskUnavailable
	}
	return task, nil
}

func (op *creation) VerifyStep(ctx context.Context, p changePlan, i int, out *writeResult) error {
	action := p.Steps[i].Action
	if action == "lxc_template.download" {
		images, err := op.localImages(ctx, p.Node, op.settings.TemplateStorage, strings.TrimPrefix(op.image, op.settings.TemplateStorage+":vztmpl/"))
		if err != nil || len(images) != 1 {
			return errors.New("image not found after download")
		}
		n := nodeInfo{Name: p.Node}
		if err := n.inspectStorage(ctx, nodes.New(op.client), op.gate.cfg.Connections[op.name].Storages); err != nil {
			return err
		}
		if len(stores(n, "rootdir", op.settings.Storage, int64(op.settings.Disk)<<30)) == 0 {
			return errors.New("root storage no longer available")
		}
		return nil
	}
	a := getArgs{ID: &p.VMID}
	a.Node, a.Detail = p.Node, "full"
	details, err := getLXC(ctx, op.target, a)
	if err != nil {
		return err
	}
	c := details.Container
	if c.Name != op.args.Hostname || c.Pool != p.Pool {
		return errors.New("unexpected guest identity")
	}
	out.Observed = &details
	expected := "stopped"
	if action == "lxc_power.start" {
		expected = "running"
	}
	if c.Status != expected {
		return errors.New("unexpected power state")
	}
	if len(*details.Pending) != 0 || details.OtherPending || len(details.PendingDelete) > 0 {
		return errors.New("unexpected pending changes")
	}
	if op.clone != nil {
		return op.verifyClone(ctx, p, action)
	}
	current := *details.Current
	unprivileged, err := strconv.ParseBool(current["unprivileged"])
	if current["unprivileged"] == "" {
		unprivileged, err = false, nil
	}
	if err != nil || unprivileged != *op.settings.Unprivileged ||
		current["cores"] != strconv.Itoa(op.settings.Cores) || current["memory"] != strconv.Itoa(op.settings.Memory) {
		return errors.New("unexpected container settings")
	}
	return nil
}
