package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
)

// Raw config retains indexed fields such as mp0 and net1 which the generated
// response struct does not capture. Never return the raw values to the client.
type guestConfig struct {
	unusedStores                               []string
	volumeSpecs                                map[string]string
	Digest, Hostname, Lock, Description, Tags  string
	Protection, Template, Unprivileged, Onboot pve.PVEBool
	Cores, Memory, Swap                        int
	Volumes                                    []volume
	Bridges                                    []string
}

type volume struct {
	Key   string `json:"disk"`
	Store string `json:"storage"`
	Mount string `json:"mount_path"`
	Bytes int64  `json:"size_bytes"`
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
	first, _, _ := strings.Cut(spec, ",")
	store, name, ok := strings.Cut(strings.TrimPrefix(first, "volume="), ":")
	size := property(spec, "size")
	invalid := errors.New("expected a managed volume with a known size")
	if !ok || store == "" || name == "" || strings.ContainsAny(store, "/=") || len(size) < 2 {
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
	return volume{Key: key, Store: store, Mount: mount, Bytes: int64(bytes)}, nil
}

func (t target) guestConfig(ctx context.Context, node string, id int64) (guestConfig, error) {
	return t.readConfig(ctx, node, id, true)
}

func (t target) readConfig(ctx context.Context, node string, id int64, current bool) (guestConfig, error) {
	path := fmt.Sprintf("/nodes/%s/lxc/%d/config", url.PathEscape(node), id)
	var query map[string]any
	if current {
		query = map[string]any{"current": 1}
	}
	raw, err := t.client.GetBytesCtx(ctx, path, query)
	var response struct{ Data json.RawMessage }
	cfg := guestConfig{volumeSpecs: map[string]string{}, Memory: 512, Swap: 512}
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &response) != nil || json.Unmarshal(response.Data, &cfg) != nil || json.Unmarshal(response.Data, &fields) != nil || cfg.Digest == "" || cfg.Lock != "" {
		return guestConfig{}, errors.New("cannot establish an unlocked guest configuration")
	}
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
			bridge := property(spec, "bridge")
			if bridge != "" {
				cfg.Bridges = append(cfg.Bridges, bridge)
			}
		case strings.HasPrefix(key, "unused"):
			store, volume, ok := strings.Cut(strings.TrimPrefix(spec, "volume="), ":")
			if !ok || !validName(store) || volume == "" || strings.ContainsAny(store, "/=,") {
				store = ""
			}
			cfg.unusedStores = append(cfg.unusedStores, store)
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
	slices.Sort(cfg.unusedStores)
	if len(cfg.Volumes) == 0 || cfg.Volumes[0].Key != "rootfs" {
		return guestConfig{}, errors.New("root volume unavailable")
	}
	return cfg, nil
}

func (cfg guestConfig) allocation(nodeCores int) allocation {
	a := allocation{Cores: cfg.Cores, Memory: cfg.Memory, Swap: cfg.Swap, Privileged: !cfg.Unprivileged.Bool()}
	if a.Cores == 0 {
		a.Cores = nodeCores
	}
	for _, v := range cfg.Volumes {
		a.Disks = append(a.Disks, v.gib())
	}
	return a
}
