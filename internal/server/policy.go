package server

import (
	"errors"
	"slices"
	"strings"
)

type limits struct {
	Cores  int `yaml:"max_cores"`
	Memory int `yaml:"max_memory"`
	Disk   int `yaml:"max_disk"`
}

// The planner supplies the resulting allocation including unchanged volumes.
type allocation struct {
	Cores, Memory, Swap int
	Disks               []int
	Privileged          bool
}

type step struct {
	Action string `json:"action"`
	Effect string `json:"effect"`
}

// Only the adapter builds a plan. Steps contain safe descriptions of the
// changes and consequences. The digest stays internal to the write path.
type changePlan struct {
	Previous, UID, Image    string
	VMID                    int64
	Node, Destination, Pool string
	Storages, Bridges       []string
	Before, After           allocation
	Overwrite               bool
	Digest                  string
	Steps                   []step
}

type actionRule struct{ readOnly, disruptive, digest bool }

var actions = map[string]actionRule{
	"cluster_info":           {readOnly: true},
	"lxc_list":               {readOnly: true},
	"lxc_get":                {readOnly: true},
	"task_get":               {readOnly: true},
	"lxc_disk.list":          {readOnly: true},
	"lxc_network.list":       {readOnly: true},
	"lxc_snapshot.list":      {readOnly: true},
	"lxc_backup.list":        {readOnly: true},
	"lxc_template.list":      {readOnly: true},
	"lxc_template.available": {readOnly: true},

	"lxc_create":            {},
	"lxc_update":            {digest: true},
	"lxc_delete":            {disruptive: true},
	"lxc_migrate":           {disruptive: true},
	"lxc_power.start":       {},
	"lxc_power.shutdown":    {disruptive: true},
	"lxc_power.stop":        {disruptive: true},
	"lxc_power.restart":     {disruptive: true},
	"lxc_disk.add":          {digest: true},
	"lxc_disk.resize":       {disruptive: true, digest: true},
	"lxc_disk.move":         {disruptive: true, digest: true},
	"lxc_disk.detach":       {disruptive: true, digest: true},
	"lxc_disk.delete":       {disruptive: true, digest: true},
	"lxc_network.add":       {disruptive: true, digest: true},
	"lxc_network.update":    {disruptive: true, digest: true},
	"lxc_network.remove":    {disruptive: true, digest: true},
	"lxc_snapshot.create":   {},
	"lxc_snapshot.rollback": {disruptive: true},
	"lxc_snapshot.delete":   {disruptive: true},
	"lxc_backup.create":     {},
	"lxc_backup.restore":    {},
	"lxc_backup.delete":     {disruptive: true},
	"lxc_template.download": {},
	"lxc_template.delete":   {disruptive: true},
	"lxc_template.convert":  {disruptive: true},
}

func matchesAction(rule, action string) bool {
	tool, _, _ := strings.Cut(action, ".")
	return rule == tool || rule == action
}

func validateActions(disabled, confirm []string) error {
	for _, name := range disabled {
		if len(matchingRules(name)) == 0 {
			return errors.New("unknown disabled tool or action")
		}
	}
	for _, name := range confirm {
		if !slices.ContainsFunc(matchingRules(name), func(r actionRule) bool { return !r.readOnly }) {
			return errors.New("unknown confirmation action")
		}
	}
	return nil
}

func matchingRules(name string) []actionRule {
	var rules []actionRule
	for action, rule := range actions {
		if matchesAction(name, action) {
			rules = append(rules, rule)
		}
	}
	return rules
}

func applies(rules []string, action string) bool {
	return slices.ContainsFunc(rules, func(rule string) bool { return matchesAction(rule, action) })
}

func (l limits) check(a allocation) error {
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

func (cfg config) authorize(name string, p changePlan) (bool, error) {
	c, err := cfg.connection(name)
	if err != nil {
		return false, err
	}
	if cfg.Mode != "safe" && cfg.Mode != "full" {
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
	if !c.Nodes.allows(p.Node) || p.Destination != "" && !c.Nodes.allows(p.Destination) || !imageOnly && !c.Pools.allows(p.Pool) {
		return false, errors.New("placement outside allowed scope")
	}
	for _, s := range p.Storages {
		if !c.Storages.allows(s) {
			return false, errors.New("storage outside allowed scope")
		}
	}
	for _, b := range p.Bridges {
		if !c.Bridges.allows(b) {
			return false, errors.New("bridge outside allowed scope")
		}
	}
	before, after := p.Before, p.After
	if (before.Privileged || after.Privileged) && !c.AllowPrivileged {
		return false, errors.New("privileged containers disabled")
	}
	// Removing an archive does not allocate guest resources.
	if !imageOnly && !(len(p.Steps) == 1 && p.Steps[0].Action == "lxc_backup.delete") {
		if err := c.Limits.check(after); err != nil {
			return false, err
		}
	}
	disruptive := p.Overwrite || before.Privileged != after.Privileged ||
		after.Cores < before.Cores || after.Memory < before.Memory || after.Swap < before.Swap
	confirm := false
	for _, s := range p.Steps {
		rule, ok := actions[s.Action]
		if !ok || rule.readOnly || s.Effect == "" || applies(cfg.DisabledTools, s.Action) {
			return false, errors.New("unknown, incomplete or disabled action")
		}
		if rule.digest && p.Digest == "" {
			return false, errors.New("missing configuration digest")
		}
		disruptive = disruptive || rule.disruptive
		confirm = confirm || applies(cfg.ConfirmActions, s.Action)
	}
	return confirm || cfg.Mode == "safe" && disruptive, nil
}
