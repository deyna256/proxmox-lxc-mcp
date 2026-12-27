// Package policy checks proposed LXC changes without access to clients or credentials.
package policy

import (
	"errors"
	"slices"
	"strings"
)

// Rules apply to all connections visible to the caller.
type Rules struct {
	Mode                          string
	DisabledTools, ConfirmActions []string
}

// Scope bounds the resources available on a single connection.
type Scope struct {
	Protected                       []int64 `yaml:"protected_vmids"`
	AllowPrivileged                 bool    `yaml:"allow_privileged"`
	Limits                          Limits
	Nodes, Storages, Bridges, Pools Allowlist
}

type Allowlist []string

// Omitted lists allow everything visible upstream. Explicit empty lists deny all.
func (l Allowlist) DeniesAll() bool         { return l != nil && len(l) == 0 }
func (l Allowlist) Allows(name string) bool { return l == nil || slices.Contains(l, name) }

// Preserve non-nil empty lists: no overlap must deny all.
func (l Allowlist) Intersect(other Allowlist) Allowlist {
	if other == nil {
		return l
	}
	out := make(Allowlist, 0, len(other))
	for _, v := range other {
		if l.Allows(v) {
			out = append(out, v)
		}
	}
	return out
}

type Limits struct {
	Cores  int `yaml:"max_cores"`
	Memory int `yaml:"max_memory"`
	Disk   int `yaml:"max_disk"`
}

func ceiling(a, b int) int {
	if a == 0 || b == 0 {
		return max(a, b)
	}
	return min(a, b)
}

// Intersect keeps the stricter ceiling for each resource. Zero is unlimited.
func (l Limits) Intersect(other Limits) Limits {
	return Limits{Cores: ceiling(l.Cores, other.Cores), Memory: ceiling(l.Memory, other.Memory), Disk: ceiling(l.Disk, other.Disk)}
}

// The planner supplies the resulting allocation including unchanged volumes.
type Allocation struct {
	Cores, Memory, Swap int
	Disks               []int
	Privileged          bool
}

type Step struct {
	Action string `json:"action"`
	Effect string `json:"effect"`
}

// Only the adapter builds a plan. Steps contain safe descriptions of the
// changes and consequences. The digest stays internal to the write path.
type Plan struct {
	Previous, UID, Image    string
	VMID                    int64
	Node, Destination, Pool string
	Storages, Bridges       []string
	Before, After           Allocation
	Overwrite               bool
	Digest                  string
	Steps                   []Step
}

type Action struct{ ReadOnly, Disruptive, digest bool }

var actions = map[string]Action{
	"node_status":            {ReadOnly: true},
	"node_metrics":           {ReadOnly: true},
	"lxc_status":             {ReadOnly: true},
	"lxc_metrics":            {ReadOnly: true},
	"cluster_info":           {ReadOnly: true},
	"lxc_list":               {ReadOnly: true},
	"lxc_get":                {ReadOnly: true},
	"task_get":               {ReadOnly: true},
	"lxc_disk.list":          {ReadOnly: true},
	"lxc_network.list":       {ReadOnly: true},
	"lxc_snapshot.list":      {ReadOnly: true},
	"lxc_backup.list":        {ReadOnly: true},
	"lxc_template.list":      {ReadOnly: true},
	"lxc_template.available": {ReadOnly: true},

	"lxc_create":            {},
	"lxc_update":            {digest: true},
	"lxc_delete":            {Disruptive: true},
	"lxc_migrate":           {Disruptive: true},
	"lxc_power.start":       {},
	"lxc_power.shutdown":    {Disruptive: true},
	"lxc_power.stop":        {Disruptive: true},
	"lxc_power.restart":     {Disruptive: true},
	"lxc_disk.add":          {digest: true},
	"lxc_disk.resize":       {Disruptive: true, digest: true},
	"lxc_disk.move":         {Disruptive: true, digest: true},
	"lxc_disk.detach":       {Disruptive: true, digest: true},
	"lxc_disk.delete":       {Disruptive: true, digest: true},
	"lxc_network.add":       {Disruptive: true, digest: true},
	"lxc_network.update":    {Disruptive: true, digest: true},
	"lxc_network.remove":    {Disruptive: true, digest: true},
	"lxc_snapshot.create":   {},
	"lxc_snapshot.rollback": {Disruptive: true},
	"lxc_snapshot.delete":   {Disruptive: true},
	"lxc_backup.create":     {},
	"lxc_backup.restore":    {},
	"lxc_backup.delete":     {Disruptive: true},
	"lxc_template.download": {},
	"lxc_template.delete":   {Disruptive: true},
	"lxc_template.convert":  {Disruptive: true},
}

// Lookup returns the rule for an exact action.
func Lookup(action string) (Action, bool) {
	rule, ok := actions[action]
	return rule, ok
}

// Known accepts a tool name or an exact action.
func Known(name string) bool {
	return known(name, false)
}

func matchesAction(rule, action string) bool {
	tool, _, _ := strings.Cut(action, ".")
	return rule == tool || rule == action
}

func ValidateActions(disabled, confirm []string) error {
	for _, name := range disabled {
		if !Known(name) {
			return errors.New("unknown disabled tool or action")
		}
	}
	for _, name := range confirm {
		if !known(name, true) {
			return errors.New("unknown confirmation action")
		}
	}
	return nil
}

func known(name string, writesOnly bool) bool {
	for action, rule := range actions {
		if matchesAction(name, action) && (!writesOnly || !rule.ReadOnly) {
			return true
		}
	}
	return false
}

func Applies(rules []string, action string) bool {
	return slices.ContainsFunc(rules, func(rule string) bool { return matchesAction(rule, action) })
}

func (l Limits) Check(a Allocation) error {
	if l.Cores > 0 && (a.Cores <= 0 || a.Cores > l.Cores) {
		return errors.New("resulting CPU allocation unknown or over limit")
	}
	if l.Memory > 0 && (a.Memory <= 0 || a.Memory > l.Memory) {
		return errors.New("resulting memory unknown or over limit")
	}
	if l.Disk > 0 {
		if len(a.Disks) == 0 {
			return errors.New("missing managed volume sizes")
		}
		remaining := l.Disk
		for _, size := range a.Disks {
			if size <= 0 || size > remaining {
				return errors.New("resulting disk usage unknown or over limit")
			}
			remaining -= size
		}
	}
	return nil
}

func Writable(mode string) bool { return mode == "safe" || mode == "full" }

// Authorize reports whether an allowed plan requires confirmation.
func (cfg Rules) Authorize(c Scope, p Plan) (bool, error) {
	if !Writable(cfg.Mode) {
		return false, errors.New("writes require safe or full mode")
	}
	// Standalone image operations affect a storage volume, not a guest.
	imageOnly := len(p.Steps) == 1 && (p.Steps[0].Action == "lxc_template.download" || p.Steps[0].Action == "lxc_template.delete")
	if imageOnly && (p.VMID != 0 || len(p.Storages) != 1 || p.Storages[0] == "" || p.Image == "") {
		return false, errors.New("invalid image placement")
	}
	if len(p.Steps) == 0 || p.Node == "" || !imageOnly && p.VMID <= 0 {
		return false, errors.New("incomplete write plan")
	}
	if slices.Contains(c.Protected, p.VMID) {
		return false, errors.New("protected VMID")
	}
	if !c.Nodes.Allows(p.Node) || p.Destination != "" && !c.Nodes.Allows(p.Destination) || !imageOnly && !c.Pools.Allows(p.Pool) {
		return false, errors.New("placement outside allowed scope")
	}
	for _, s := range p.Storages {
		if !c.Storages.Allows(s) {
			return false, errors.New("storage outside allowed scope")
		}
	}
	for _, b := range p.Bridges {
		if !c.Bridges.Allows(b) {
			return false, errors.New("bridge outside allowed scope")
		}
	}
	before, after := p.Before, p.After
	if (before.Privileged || after.Privileged) && !c.AllowPrivileged {
		return false, errors.New("privileged containers disabled")
	}
	// Removing an archive does not allocate guest resources.
	if !imageOnly && !(len(p.Steps) == 1 && p.Steps[0].Action == "lxc_backup.delete") {
		if err := c.Limits.Check(after); err != nil {
			return false, err
		}
	}
	disruptive := p.Overwrite || before.Privileged != after.Privileged ||
		after.Cores < before.Cores || after.Memory < before.Memory || after.Swap < before.Swap
	confirm := false
	for _, s := range p.Steps {
		rule, ok := actions[s.Action]
		if !ok || rule.ReadOnly || s.Effect == "" || Applies(cfg.DisabledTools, s.Action) {
			return false, errors.New("unknown, incomplete or disabled action")
		}
		if rule.digest && p.Digest == "" {
			return false, errors.New("missing configuration digest")
		}
		disruptive = disruptive || rule.Disruptive
		confirm = confirm || Applies(cfg.ConfirmActions, s.Action)
	}
	return confirm || cfg.Mode == "safe" && disruptive, nil
}
