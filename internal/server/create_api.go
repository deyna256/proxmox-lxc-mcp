package server

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"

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

var imageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]*\.(?i:tar(?:\.(?:gz|xz|zst|bz2))?)$`)
var osAlias = regexp.MustCompile(`^[a-z][a-z0-9]*-[0-9]+(\.[0-9]+)?$`)

func matchesImage(want, file string) bool {
	return imageName.MatchString(file) && (want == "" || file == want || osAlias.MatchString(want) && strings.HasPrefix(file, want+"-standard_") && strings.Contains(file, "_amd64.tar"))
}

func (t target) localImages(ctx context.Context, node, storage, want string) ([]templateSource, error) {
	rows, err := nodes.New(t.client).ListStorageContent(ctx, node, storage, &nodes.ListStorageContentParams{Content: new("vztmpl")})
	if err != nil || rows == nil || *rows == nil {
		return nil, errors.New("cannot list local images")
	}
	var found []templateSource
	for _, row := range *rows {
		var v struct {
			Volid       string
			Size, Ctime int64
		}
		if json.Unmarshal(row, &v) != nil || v.Volid == "" {
			return nil, errors.New("invalid local image response")
		}
		file, ok := strings.CutPrefix(v.Volid, storage+":vztmpl/")
		if !ok || file == "" {
			return nil, errors.New("unexpected local image volume")
		}
		if matchesImage(want, file) {
			found = append(found, templateSource{Source: "image", Node: node, Image: v.Volid, Size: v.Size, Timestamp: v.Ctime})
		}
	}
	return found, nil
}

func (t target) catalogue(ctx context.Context, node, want string) ([]templateSource, error) {
	rows, err := nodes.New(t.client).ListAplinfo(ctx, node)
	if err != nil || rows == nil || *rows == nil {
		return nil, errors.New("cannot read the Proxmox appliance catalogue")
	}
	var found []templateSource
	for _, row := range *rows {
		var item struct {
			Template, Type, Source string
			Size                   json.Number
		}
		if json.Unmarshal(row, &item) != nil {
			return nil, errors.New("invalid catalogue entry")
		}
		if item.Source != "http://download.proxmox.com/images" && item.Source != "https://download.proxmox.com/images" {
			continue
		}
		if item.Type != "lxc" && item.Type != "openvz" || !matchesImage(want, item.Template) {
			continue
		}
		var size int64
		if item.Size != "" {
			size, err = item.Size.Int64()
			if err != nil || size <= 0 {
				return nil, errors.New("invalid image size")
			}
		}
		found = append(found, templateSource{Source: "catalogue", Node: node, Image: item.Template, Size: size})
	}
	return found, nil
}

func (t target) catalogueImage(ctx context.Context, n proxmox.Node, storage, want string, reserve int64) (string, error) {
	items, err := t.catalogue(ctx, n.Name, want)
	if err != nil {
		return "", err
	}
	if len(items) != 1 {
		return "", errors.New("select one matching official archive using lxc_template available")
	}
	// Catalogue size is optional. Recheck root storage after downloading.
	required := max(items[0].Size, 1) + reserve
	if required < 0 || len(n.Stores("vztmpl", storage, required)) == 0 {
		return "", errors.New("insufficient space for image and disk")
	}
	return storage + ":vztmpl/" + items[0].Image, nil
}

func (t target) downloadImage(ctx context.Context, node, storage, image string) (string, error) {
	file := strings.TrimPrefix(image, storage+":vztmpl/")
	raw, err := nodes.New(t.client).CreateAplinfo(ctx, node, &nodes.CreateAplinfoParams{Storage: storage, Template: file})
	return t.taskResponse(node, "download", file, raw, err)
}

func (op *creation) ApplyStep(ctx context.Context, p policy.Plan, i int) (string, error) {
	api := nodes.New(op.client)
	r := op.settings
	var raw *json.RawMessage
	var err error
	var kind string
	id := strconv.FormatInt(p.VMID, 10)
	switch p.Steps[i].Action {
	case "lxc_template.download":
		return op.downloadImage(ctx, p.Node, r.TemplateStorage, op.image)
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
	return t.checkTask(node, kind, id, task)
}

func (t target) checkTask(node, kind, id, task string) (string, error) {
	ref, err := t.taskRef(node, task)
	if err != nil || ref.kind != kind || ref.id != id {
		return "", errTaskUnavailable
	}
	return task, nil
}

func usableImage(images []templateSource) bool {
	return len(images) == 1 && images[0].Size > 0
}

func (op *creation) VerifyStep(ctx context.Context, p policy.Plan, i int, out *writeResult) error {
	action := p.Steps[i].Action
	if action == "lxc_template.download" {
		images, err := op.localImages(ctx, p.Node, op.settings.TemplateStorage, strings.TrimPrefix(op.image, op.settings.TemplateStorage+":vztmpl/"))
		if err != nil || !usableImage(images) {
			return errors.New("image not found after download")
		}
		return op.checkDiskSpace(ctx, p.Node, op.settings.Storage, int64(op.settings.Disk)<<30)
	}
	a := getArgs{ID: &p.VMID}
	a.Node, a.Detail = p.Node, "full"
	details, err := getLXC(ctx, op.target, a)
	if action == "lxc_create" && errors.Is(err, errContainerUnavailable) {
		return errAwaitInventory
	}
	if err != nil {
		return err
	}
	c := details.Container
	if action == "lxc_create" && c.Name == op.args.Hostname && c.Pool == "" && p.Pool != "" {
		return errAwaitInventory
	}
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
	cfg, err := op.guestConfig(ctx, p.Node, p.VMID)
	if err != nil {
		return err
	}
	r := op.settings
	if cfg.Template.Bool() || cfg.Hostname != op.args.Hostname || cfg.Memory != r.Memory || cfg.Cores != r.Cores ||
		cfg.Unprivileged.Bool() != *r.Unprivileged || cfg.Swap != *r.Swap || cfg.Onboot.Bool() != *r.Onboot ||
		len(cfg.Volumes) != 1 || len(cfg.Unused) != 0 || cfg.Volumes[0].Store != r.Storage || cfg.Volumes[0].Bytes != int64(r.Disk)<<30 ||
		len(cfg.networks) != len(op.network) {
		return errors.New("created guest differs from the checked plan")
	}
	for index, spec := range op.network {
		want, err := netProperties(spec)
		if err != nil || !want.matches(cfg.networks["net"+strconv.Itoa(index)]) {
			return errors.New("unexpected guest network")
		}
	}
	return nil
}
