package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"golang.org/x/crypto/ssh"
)

type createArgs struct {
	clusterArgs
	writeOptions
	Template        string    `json:"template,omitempty" jsonschema:"Exact template hostname or VMID as a string. Mutually exclusive with os."`
	CloneMode       string    `json:"clone_mode,omitempty" jsonschema:"full (default) or linked for templates."`
	Hostname        string    `json:"hostname"`
	VMID            *int64    `json:"vmid,omitempty"`
	Preset          string    `json:"preset,omitempty"`
	OS              string    `json:"os,omitempty" jsonschema:"An alias such as debian-13 or an exact image filename or volume ID."`
	Storage         string    `json:"storage,omitempty"`
	TemplateStorage string    `json:"template_storage,omitempty"`
	Pool            string    `json:"pool,omitempty"`
	Cores           *int      `json:"cores,omitempty"`
	Memory          *int      `json:"memory,omitempty"`
	Swap            *int      `json:"swap,omitempty"`
	Disk            *int      `json:"disk,omitempty"`
	Networks        []network `json:"networks,omitempty"`
	Start           *bool     `json:"start,omitempty"`
	Onboot          *bool     `json:"onboot,omitempty"`
	Unprivileged    *bool     `json:"unprivileged,omitempty"`
	AutoDownload    *bool     `json:"auto_download,omitempty"`
	Keys            []string  `json:"ssh_public_keys,omitempty"`
}

type creation struct {
	target
	args     createArgs
	clone    *cloneState
	settings preset
	image    string
	network  map[int]string
}

func value[T any](p *T, fallback T) T {
	if p != nil {
		return *p
	}
	return fallback
}

var labelPattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func validHostname(name string) bool {
	return len(name) <= 253 && !slices.ContainsFunc(strings.Split(name, "."), func(s string) bool { return !labelPattern.MatchString(s) })
}

func (a createArgs) resolve(cfg *config, c connection) (preset, error) {
	if !validHostname(a.Hostname) {
		return preset{}, errors.New("invalid hostname")
	}
	if a.VMID != nil && (*a.VMID < 100 || *a.VMID > 999999999) {
		return preset{}, errors.New("invalid VMID")
	}
	for _, key := range a.Keys {
		_, _, opts, rest, err := ssh.ParseAuthorizedKey([]byte(key))
		if err != nil || len(opts) > 0 || len(rest) > 0 || strings.ContainsAny(key, "\r\n") {
			return preset{}, errors.New("supply one OpenSSH public key per entry without options")
		}
	}
	p, ok := cfg.Presets[a.Preset]
	if a.Preset != "" && !ok {
		return preset{}, errors.New("unknown preset")
	}
	d, s := c.Defaults, cfg.Defaults
	r := preset{
		Node:            cmp.Or(a.Node, p.Node, d.Node, s.Node),
		Storage:         cmp.Or(a.Storage, p.Storage, d.Storage, s.Storage),
		TemplateStorage: cmp.Or(a.TemplateStorage, p.TemplateStorage, d.TemplateStorage, s.TemplateStorage),
		Pool:            cmp.Or(a.Pool, p.Pool, d.Pool, s.Pool),
		Cores:           value(a.Cores, cmp.Or(p.Cores, d.Cores, s.Cores)),
		Memory:          value(a.Memory, cmp.Or(p.Memory, d.Memory, s.Memory)),
		Swap:            cmp.Or(a.Swap, p.Swap, d.Swap, s.Swap),
		Disk:            value(a.Disk, cmp.Or(p.Disk, d.Disk, s.Disk)),
		Start:           cmp.Or(a.Start, p.Start, d.Start, s.Start, new(true)),
		Onboot:          cmp.Or(a.Onboot, p.Onboot, d.Onboot, s.Onboot),
		Unprivileged:    cmp.Or(a.Unprivileged, p.Unprivileged, d.Unprivileged, s.Unprivileged),
	}
	if a.OS != "" && a.Template != "" {
		return preset{}, errors.New("choose only one of os and template")
	}
	for _, src := range []preset{{OS: a.OS, Template: a.Template}, p, d, s} {
		if src.OS != "" || src.Template != "" {
			r.OS, r.Template = src.OS, src.Template
			break
		}
	}
	if value(a.Cores, 1) < 1 || value(a.Memory, 16) < 16 || value(a.Disk, 1) < 1 ||
		!r.valid() || r.Disk > 1<<32 {
		return preset{}, errors.New("invalid CPU, memory, swap or disk size")
	}
	if r.Template != "" {
		if a.CloneMode != "" && a.CloneMode != "full" && a.CloneMode != "linked" {
			return preset{}, errors.New("clone_mode must be full or linked")
		}
		if a.AutoDownload != nil || a.Keys != nil || a.TemplateStorage != "" {
			return preset{}, errors.New("auto_download, ssh_public_keys and template_storage require an image")
		}
		return r, nil
	}
	if a.CloneMode != "" {
		return preset{}, errors.New("clone_mode requires a template")
	}
	r.Cores = cmp.Or(r.Cores, 1)
	r.Memory = cmp.Or(r.Memory, 512)
	r.Disk = cmp.Or(r.Disk, 8)
	r.Swap = cmp.Or(r.Swap, new(512))
	r.Onboot = cmp.Or(r.Onboot, new(false))
	r.Unprivileged = cmp.Or(r.Unprivileged, new(true))
	if r.OS == "" {
		return preset{}, errors.New("select an OS image, template or preset")
	}
	if store, file, ok := strings.Cut(r.OS, ":vztmpl/"); ok {
		if store == "" || a.TemplateStorage != "" && a.TemplateStorage != store {
			return preset{}, errors.New("conflicting image storage")
		}
		r.TemplateStorage, r.OS = store, file
	}
	return r, nil
}

func choose(field, want string, items []string) (string, error) {
	if want != "" && slices.Contains(items, want) {
		return want, nil
	}
	if want == "" && len(items) == 1 {
		return items[0], nil
	}
	return "", fmt.Errorf("select an eligible %s using cluster_info", field)
}

func (op *creation) Plan(ctx context.Context) (policy.Plan, error) {
	c := op.gate.cfg.Connections[op.name]
	r, err := op.args.resolve(op.gate.cfg, c)
	if err != nil {
		return policy.Plan{}, err
	}
	info, err := discover(ctx, op.client, c, r.Node)
	if err != nil {
		return policy.Plan{}, err
	}
	if r.Pool != "" || len(info.Pools) > 0 || c.Pools != nil {
		r.Pool, err = choose("pool", r.Pool, info.Pools)
		if err != nil {
			return policy.Plan{}, err
		}
	}
	if r.Template != "" {
		return op.planClone(ctx, r, info)
	}
	auto := value(op.args.AutoDownload, value(c.AutoDownload, true))
	place, err := op.place(ctx, info.Nodes, r, auto)
	if err != nil {
		return policy.Plan{}, err
	}
	n := place.node
	r.Node, r.TemplateStorage = n.Name, place.store
	r.Storage, err = choose("storage", r.Storage, place.roots)
	if err != nil {
		return policy.Plan{}, err
	}
	nets, bridges, err := resolveNetworks(op.args.Networks, n.Bridges)
	if err != nil {
		return policy.Plan{}, err
	}
	id, err := op.freeID(ctx, op.args.VMID)
	if err != nil {
		return policy.Plan{}, err
	}
	op.settings, op.network = r, nets
	image := place.image
	download := image == ""
	if download {
		var reserve int64
		if r.Storage == r.TemplateStorage {
			reserve = int64(r.Disk) << 30
		}
		image, err = op.catalogueImage(ctx, n, r.TemplateStorage, r.OS, reserve)
		if err != nil {
			return policy.Plan{}, err
		}
	}
	op.image = image
	plan := policy.Plan{
		Node: n.Name, VMID: id, Pool: r.Pool, Digest: place.digest, Storages: []string{r.Storage, r.TemplateStorage}, Bridges: bridges,
		After: policy.Allocation{Cores: r.Cores, Memory: r.Memory, Swap: *r.Swap, Disks: []int{r.Disk}, Privileged: !*r.Unprivileged},
	}
	if download {
		plan.Steps = append(plan.Steps, policy.Step{Action: "lxc_template.download", Effect: "download " + image + " from the Proxmox catalogue"})
	}
	effect := fmt.Sprintf("create %s from %s with %d cores, %d MiB memory, %d MiB swap, %d GiB on %s, pool %q, networks %v, unprivileged=%t, onboot=%t, %d SSH keys", op.args.Hostname, image, r.Cores, r.Memory, *r.Swap, r.Disk, r.Storage, r.Pool, nets, *r.Unprivileged, *r.Onboot, len(op.args.Keys))
	plan.Steps = append(plan.Steps, policy.Step{Action: "lxc_create", Effect: effect})
	if *r.Start {
		plan.Steps = append(plan.Steps, policy.Step{Action: "lxc_power.start", Effect: "start the new container"})
	}
	return plan, nil
}

func stores(n nodeInfo, kind, want string, required int64) []string {
	var result []string
	for _, s := range n.Storages {
		if (want == "" || s.Name == want) && s.Available >= required && slices.Contains(s.Content, kind) {
			result = append(result, s.Name)
		}
	}
	return result
}

type placement struct {
	node                 nodeInfo
	roots                []string
	store, image, digest string
}

func (op *creation) place(ctx context.Context, nodes []nodeInfo, r preset, auto bool) (placement, error) {
	if !osAlias.MatchString(r.OS) && !imageName.MatchString(r.OS) {
		return placement{}, errors.New("supply an OS alias or exact template archive")
	}
	var choices []placement
	for _, n := range nodes {
		if !strings.HasPrefix(n.Version, "9.") || !n.fits(r.Cores, r.Memory) {
			continue
		}
		roots := stores(n, "rootdir", r.Storage, int64(r.Disk)<<30)
		if len(roots) == 0 || len(n.Bridges) == 0 && op.args.Networks == nil {
			continue
		}
		if slices.ContainsFunc(op.args.Networks, func(net network) bool { return net.Bridge != "" && !slices.Contains(n.Bridges, net.Bridge) }) {
			continue
		}
		for _, store := range stores(n, "vztmpl", r.TemplateStorage, 0) {
			p := placement{node: n, roots: roots, store: store}
			images, err := op.localImages(ctx, n.Name, store, r.OS)
			if err != nil {
				return placement{}, err
			}
			switch len(images) {
			case 0:
				if !auto {
					continue
				}
			case 1:
				if !usableImage(images) {
					return placement{}, errors.New("local image is empty or has unknown size")
				}
				p.image = images[0].Image
				p.digest = images[0].identity()
			default:
				return placement{}, errors.New("multiple local images match, specify an exact image")
			}
			choices = append(choices, p)
		}
	}
	if len(choices) == 0 && !auto {
		return placement{}, errors.New("no eligible node with a matching image and auto_download disabled")
	}
	if len(choices) != 1 {
		return placement{}, errors.New("select one eligible Proxmox VE 9 node and template_storage using cluster_info")
	}
	return choices[0], nil
}

func (n nodeInfo) fits(cores, memory int) bool {
	return n.Cores > 0 && n.Cores >= cores && n.Used != nil && *n.Used >= 0 && n.Memory >= *n.Used && (n.Memory-*n.Used)>>20 >= int64(memory)
}
