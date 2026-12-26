package server

import (
	"cmp"
	"context"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"

	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var templateActions = map[string]string{
	"list":      "list local images and guest templates",
	"available": "list official Proxmox catalogue images",
	"download":  "download one official image to storage",
	"delete":    "permanently remove an exact local image",
	"convert":   "convert a stopped container to a template that cannot start",
}

type templateArgs struct {
	existingArgs
	writeOptions
	Action  string `json:"action"`
	Storage string `json:"storage,omitempty" jsonschema:"Image storage for download or delete. Optional filter for list."`
	Image   string `json:"image,omitempty" jsonschema:"Official filename or OS alias for download. Exact local volume ID for delete."`
	Limit   *int   `json:"limit,omitempty"`
	Offset  *int   `json:"offset,omitempty"`
}

type templateSource struct {
	Source    string `json:"source"`
	Node      string `json:"node"`
	Image     string `json:"image,omitempty"`
	Size      int64  `json:"size_bytes,omitempty"`
	Timestamp int64  `json:"timestamp,omitempty"`
	ID        int64  `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
}

type templateResult struct {
	writeResult
	Items      *[]templateSource `json:"items,omitempty"`
	NextOffset int               `json:"next_offset,omitempty"`
}

func templateTool(ctx context.Context, t target, req *mcp.CallToolRequest, a templateArgs) (*mcp.CallToolResult, templateResult, error) {
	if policy.Applies(t.gate.cfg.DisabledTools, "lxc_template."+a.Action) {
		return nil, templateResult{}, errors.New("template action disabled")
	}
	if a.Action != "convert" && (a.ID != nil || a.Name != "") {
		return nil, templateResult{}, errors.New("only convert accepts a guest target")
	}
	if a.Action == "list" || a.Action == "available" {
		offset := value(a.Offset, 0)
		limit, valid := pageLimit(a.Limit, offset)
		if a.Image != "" || a.writeOptions != (writeOptions{}) || a.Action == "available" && a.Storage != "" || !valid {
			return nil, templateResult{}, errors.New("check template filters and pagination")
		}
		ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		items, err := t.templateSources(ctx, a)
		if err != nil {
			return nil, templateResult{}, err
		}
		page := templateResult{writeResult: writeResult{Connection: t.name, Node: a.Node, Status: "completed"}}
		page.Items, page.NextOffset = resultPage(items, offset, limit)
		return nil, page, nil
	}
	if a.Limit != nil || a.Offset != nil {
		return nil, templateResult{}, errors.New("pagination is only available for reads")
	}
	op := &templateChange{target: t, args: a}
	res, w, err := t.write(ctx, req, op, a.writeOptions)
	return res, templateResult{writeResult: w}, err
}

func (t target) templateSources(ctx context.Context, a templateArgs) ([]templateSource, error) {
	c := t.gate.cfg.Connections[t.name]
	api := nodes.New(t.client)
	ns, err := proxmox.OnlineNodes(ctx, api, c.Nodes, a.Node)
	if err != nil {
		return nil, err
	}
	items := []templateSource{}
	for _, n := range ns {
		if a.Action == "available" {
			rows, err := t.catalogue(ctx, n.Name, "")
			if err != nil {
				return nil, err
			}
			items = append(items, rows...)
			continue
		}
		if err := n.InspectStorage(ctx, api, c.Storages); err != nil {
			return nil, err
		}
		for _, store := range n.Stores("vztmpl", a.Storage, 0) {
			rows, err := t.localImages(ctx, n.Name, store, "")
			if err != nil {
				return nil, err
			}
			items = append(items, rows...)
		}
	}
	if a.Action == "list" && a.Storage == "" {
		guests, err := visibleContainers(ctx, t, a.Node)
		if err != nil {
			return nil, err
		}
		for _, g := range guests {
			if g.template {
				items = append(items, templateSource{Source: "template", Node: g.Node, ID: g.ID, Name: g.Name})
			}
		}
	}
	slices.SortFunc(items, func(a, b templateSource) int {
		return cmp.Or(strings.Compare(a.Node, b.Node), strings.Compare(a.Source, b.Source), strings.Compare(a.Image, b.Image), cmp.Compare(a.ID, b.ID))
	})
	return items, nil
}

type templateChange struct {
	target
	args            templateArgs
	image, hostname string
}

func (op *templateChange) Plan(ctx context.Context) (policy.Plan, error) {
	a := op.args
	if a.Action == "convert" {
		return op.planConversion(ctx)
	}
	if !storageName.MatchString(a.Storage) || a.Image == "" {
		return policy.Plan{}, errors.New("supply image and storage")
	}
	n, err := op.storageNode(ctx, a.Node, a.Storage, "vztmpl")
	if err != nil {
		return policy.Plan{}, err
	}
	prefix := a.Storage + ":vztmpl/"
	p := policy.Plan{Node: n.Name, Storages: []string{a.Storage}}
	switch a.Action {
	case "download":
		op.image, err = op.catalogueImage(ctx, n, a.Storage, a.Image, 0)
		if err != nil {
			return policy.Plan{}, err
		}
		local, err := op.localImages(ctx, n.Name, a.Storage, strings.TrimPrefix(op.image, prefix))
		if err != nil || len(local) != 0 {
			return policy.Plan{}, errors.New("cannot establish that the image is absent")
		}
		p.Steps = []policy.Step{{Action: "lxc_template.download", Effect: "download " + op.image + " from the Proxmox catalogue"}}
	case "delete":
		file, ok := strings.CutPrefix(a.Image, prefix)
		if !ok || !imageName.MatchString(file) {
			return policy.Plan{}, errors.New("supply an exact local image volume ID from list")
		}
		local, err := op.localImages(ctx, n.Name, a.Storage, file)
		if err != nil || !usableImage(local) || local[0].Timestamp <= 0 {
			return policy.Plan{}, errors.New("cannot identify one local image")
		}
		op.image = a.Image
		p.Digest = local[0].identity()
		p.Steps = []policy.Step{{Action: "lxc_template.delete", Effect: "permanently remove " + op.image}}
	default:
		return policy.Plan{}, errors.New("unknown template action")
	}
	p.Image = op.image
	return p, nil
}

func (image templateSource) identity() string {
	return fmt.Sprintf("%d:%d", image.Size, image.Timestamp)
}

func (op *templateChange) planConversion(ctx context.Context) (policy.Plan, error) {
	a := op.args
	if a.Storage != "" || a.Image != "" {
		return policy.Plan{}, errors.New("convert accepts only a guest target and write options")
	}
	state, err := op.inspectGuest(ctx, a.existingArgs)
	if err != nil {
		return policy.Plan{}, err
	}
	p := state.Plan
	c, err := state.standalone(ctx, op.client)
	if state.protected() || err != nil || c.Status != "stopped" {
		return policy.Plan{}, errors.New("select an unprotected stopped container outside HA management")
	}
	tree, err := op.snapshots(ctx, c.Node, c.ID)
	if err != nil || tree.digest != p.Digest || tree.running || len(tree.items) != 0 {
		return policy.Plan{}, errors.New("conversion requires a stopped container without snapshots")
	}
	op.hostname = c.Name
	p.Previous, p.UID = c.Status, c.uid
	p.Steps = []policy.Step{{Action: "lxc_template.convert", Effect: fmt.Sprintf("convert %q to a template, the guest cannot start after conversion", c.Name)}}
	return p, nil
}

func (op *templateChange) ApplyStep(ctx context.Context, p policy.Plan, _ int) (string, error) {
	a := op.args
	switch a.Action {
	case "download":
		return op.downloadImage(ctx, p.Node, a.Storage, op.image)
	case "delete":
		raw, err := nodes.New(op.client).DeleteStorageContent(ctx, p.Node, a.Storage, op.image, nil)
		return op.taskResponse(p.Node, "imgdel", a.Storage, raw, err)
	case "convert":
		// PVE 9.3 starts a worker and returns null. Preserve a UPID if
		// supplied instead of discarding it via CreateLxcTemplate.
		path := fmt.Sprintf("/nodes/%s/lxc/%d/template", url.PathEscape(p.Node), p.VMID)
		data, err := op.client.PostCtx(ctx, path, nil)
		if err != nil {
			return "", errors.New("cannot submit template conversion")
		}
		if data == nil {
			return "", errAwaitInventory
		}
		task, _ := data.(string)
		return op.checkTask(p.Node, "vztemplate", strconv.FormatInt(p.VMID, 10), task)
	default:
		return "", errors.New("unknown template action")
	}
}

func (op *templateChange) VerifyStep(ctx context.Context, p policy.Plan, _ int, out *writeResult) error {
	a := op.args
	if a.Action == "convert" {
		c, err := (existingArgs{clusterArgs: clusterArgs{Node: p.Node}, ID: &p.VMID}).resolve(ctx, op.target)
		if err == nil && !c.template && out.TaskID == "" && c.Pool == p.Pool && c.Name == op.hostname {
			return errAwaitInventory
		}
		if err != nil || !c.template || c.Pool != p.Pool || c.refresh(ctx, op.client, nil) != nil || c.Status != "stopped" || c.Name != op.hostname || p.UID != "" && c.uid != p.UID {
			return errors.New("cannot verify converted guest")
		}
		cfg, err := op.guestConfig(ctx, p.Node, p.VMID)
		if err != nil || !cfg.Template.Bool() || cfg.Hostname != op.hostname {
			return errors.New("template flag missing in guest configuration")
		}
		out.Power = c.Status
		return nil
	}
	images, err := op.localImages(ctx, p.Node, a.Storage, strings.TrimPrefix(op.image, a.Storage+":vztmpl/"))
	if err != nil || a.Action == "download" && !usableImage(images) || a.Action == "delete" && len(images) != 0 {
		return errors.New("cannot verify image inventory")
	}
	out.Removed = a.Action == "delete"
	return nil
}
