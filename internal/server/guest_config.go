package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
)

// Raw config retains indexed fields such as mp0 and net1 which the generated
// response struct does not capture. Never return the raw values to the client.
type guestConfig struct {
	networks                                        map[string]netFields
	Unused                                          []volume
	volumeSpecs                                     map[string]string
	Digest, Hostname, Lock, Description, Tags, Meta string
	Protection, Template, Unprivileged, Onboot      pve.PVEBool
	Cores, Memory, Swap                             int
	Volumes                                         []volume
	Bridges                                         []string
}

type volume struct {
	backup, readOnly bool
	ID               string `json:"volume_id,omitempty"`
	Key              string `json:"disk"`
	Store            string `json:"storage"`
	Mount            string `json:"mount_path,omitempty"`
	Bytes            int64  `json:"size_bytes,omitempty"`
}

var indexedSetting = regexp.MustCompile(`^(mp|net|dev|unused)[0-9]+$`)

func property(spec, key string) string {
	for field := range strings.SplitSeq(spec, ",") {
		k, v, ok := strings.Cut(field, "=")
		if ok && k == key {
			return v
		}
	}
	return ""
}

func (v volume) gib() int { return int((v.Bytes + (1 << 30) - 1) >> 30) }

func parseVolume(key, spec string) (volume, error) {
	store, id, err := volumeIdentity(spec)
	size := property(spec, "size")
	invalid := errors.New("expected a managed volume with a known size")
	if err != nil || len(size) < 2 {
		return volume{}, invalid
	}
	unit := strings.IndexByte("KMGT", size[len(size)-1])
	count, err := strconv.ParseUint(size[:len(size)-1], 10, 63)
	if err != nil || unit < 0 || count == 0 || count > (1<<62)>>(10*(unit+1)) {
		return volume{}, invalid
	}
	bytes := count << (10 * (unit + 1))
	mount := property(spec, "mp")
	if key == "rootfs" {
		mount = "/"
	}
	if !strings.HasPrefix(mount, "/") {
		return volume{}, invalid
	}
	return volume{
		ID: id, Key: key, Store: store, Mount: mount, Bytes: int64(bytes),
		backup: property(spec, "backup") == "1", readOnly: property(spec, "ro") == "1",
	}, nil
}

func (v volume) sameMount(other volume) bool {
	return v.Key == other.Key && v.Mount == other.Mount && v.backup == other.backup && v.readOnly == other.readOnly
}

func (t target) guestConfig(ctx context.Context, node string, id int64) (guestConfig, error) {
	return t.readConfig(ctx, node, id, true)
}

func (t target) configFields(ctx context.Context, node string, id int64, current bool) (guestConfig, map[string]json.RawMessage, error) {
	path := fmt.Sprintf("/nodes/%s/lxc/%d/config", url.PathEscape(node), id)
	var query map[string]any
	if current {
		query = map[string]any{"current": 1}
	}
	raw, err := t.client.GetBytesCtx(ctx, path, query)
	if err != nil {
		return guestConfig{}, nil, errors.New("cannot read guest configuration")
	}
	return decodeConfig(raw, true)
}

func decodeConfig(raw []byte, requireDigest bool) (guestConfig, map[string]json.RawMessage, error) {
	var response struct{ Data json.RawMessage }
	cfg := guestConfig{networks: map[string]netFields{}, volumeSpecs: map[string]string{}, Memory: 512, Swap: 512}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &response) != nil || json.Unmarshal(response.Data, &cfg) != nil || json.Unmarshal(response.Data, &fields) != nil || requireDigest && cfg.Digest == "" || cfg.Lock != "" {
		return guestConfig{}, nil, errors.New("cannot establish an unlocked guest configuration")
	}
	for i := range 32 {
		key := "net" + strconv.Itoa(i)
		data, ok := fields[key]
		if !ok {
			continue
		}
		var spec string
		if json.Unmarshal(data, &spec) != nil {
			return guestConfig{}, nil, errors.New("invalid interface configuration")
		}
		props, err := netProperties(spec)
		if err != nil {
			return guestConfig{}, nil, err
		}
		cfg.networks[key] = props
		if bridge := props["bridge"]; bridge != "" {
			cfg.Bridges = append(cfg.Bridges, bridge)
		}
		delete(fields, key)
	}
	return cfg, fields, nil
}

func (t target) readConfig(ctx context.Context, node string, id int64, current bool) (guestConfig, error) {
	cfg, fields, err := t.configFields(ctx, node, id, current)
	if err != nil {
		return guestConfig{}, err
	}
	return cfg.withVolumes(fields)
}

func (cfg guestConfig) withVolumes(fields map[string]json.RawMessage) (guestConfig, error) {
	for key, data := range fields {
		if key != "rootfs" && !indexedSetting.MatchString(key) {
			continue
		}
		var spec string
		if json.Unmarshal(data, &spec) != nil {
			return guestConfig{}, errors.New("invalid guest setting")
		}
		switch {
		case strings.HasPrefix(key, "net"):
			return guestConfig{}, errors.New("unsupported interface index")
		case strings.HasPrefix(key, "unused"):
			store, id, err := volumeIdentity(spec)
			if err != nil {
				return guestConfig{}, err
			}
			cfg.Unused = append(cfg.Unused, volume{Key: key, ID: id, Store: store})
			cfg.volumeSpecs[key] = spec
		case strings.HasPrefix(key, "dev"):
			return guestConfig{}, errors.New("device mounts are unsupported")
		default:
			v, err := parseVolume(key, spec)
			if err != nil {
				return guestConfig{}, err
			}
			cfg.volumeSpecs[key] = spec
			cfg.Volumes = append(cfg.Volumes, v)
		}
	}
	slices.SortFunc(cfg.Volumes, func(a, b volume) int { return strings.Compare(b.Key, a.Key) })
	slices.Sort(cfg.Bridges)
	slices.SortFunc(cfg.Unused, func(a, b volume) int { return strings.Compare(a.Key, b.Key) })
	if len(cfg.Volumes) == 0 || cfg.Volumes[0].Key != "rootfs" {
		return guestConfig{}, errors.New("root volume unavailable")
	}
	return cfg, nil
}

func (cfg guestConfig) allocation(nodeCores int) policy.Allocation {
	a := policy.Allocation{Cores: cfg.Cores, Memory: cfg.Memory, Swap: cfg.Swap, Privileged: !cfg.Unprivileged.Bool()}
	if a.Cores == 0 {
		a.Cores = nodeCores
	}
	for _, v := range cfg.Volumes {
		a.Disks = append(a.Disks, v.gib())
	}
	return a
}

var storageName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._-]*$`)

func volumeIdentity(spec string) (string, string, error) {
	first, _, _ := strings.Cut(spec, ",")
	id := strings.TrimPrefix(first, "volume=")
	store, name, ok := strings.Cut(id, ":")
	if !ok || !storageName.MatchString(store) || name == "" || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\r\n") {
		return "", "", errors.New("expected a managed volume ID")
	}
	return store, id, nil
}

func (actual guestConfig) sameSettings(saved guestConfig) bool {
	return !actual.Template.Bool() && actual.Hostname == saved.Hostname &&
		actual.Cores == saved.Cores && actual.Memory == saved.Memory && actual.Swap == saved.Swap &&
		actual.Unprivileged == saved.Unprivileged && actual.Onboot == saved.Onboot &&
		actual.Protection == saved.Protection && actual.Tags == saved.Tags &&
		maps.EqualFunc(actual.networks, saved.networks, maps.Equal[netFields, netFields])
}

// Bind actions requiring a standalone container to its observed identity.
func (s guestPlan) standalone(ctx context.Context, client pve.Client) (containerInfo, error) {
	guest := s.guest
	if err := guest.refresh(ctx, client, nil); err != nil {
		return containerInfo{}, err
	}
	if guest.Name == "" || guest.Name != s.current.Hostname || !guest.unmanaged {
		return containerInfo{}, errors.New("cannot establish guest identity outside HA management")
	}
	return guest, nil
}
