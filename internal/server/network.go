package server

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type network struct {
	ID       string   `json:"id" jsonschema:"Interface slot net0 through net31."`
	Name     string   `json:"name,omitempty"`
	Bridge   string   `json:"bridge,omitempty"`
	IP       string   `json:"ip,omitempty" jsonschema:"IPv4 prefix, dhcp or manual."`
	GW       string   `json:"gw,omitempty"`
	IP6      string   `json:"ip6,omitempty" jsonschema:"IPv6 prefix, auto, dhcp or manual."`
	GW6      string   `json:"gw6,omitempty"`
	Tag      *int     `json:"tag,omitempty"`
	MTU      *int     `json:"mtu,omitempty"`
	MAC      string   `json:"mac,omitempty"`
	Firewall *bool    `json:"firewall,omitempty"`
	Rate     *float64 `json:"rate,omitempty"`
}

var ifaceName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,14}$`)

func resolveNetworks(request []network, available []string) (map[int]string, []string, error) {
	if request == nil {
		request = []network{{ID: "net0", IP: "dhcp"}}
	}
	nets := make(map[int]string, len(request))
	specs := make(map[string]netFields, len(request))
	var bridges []string
	for _, n := range request {
		index, err := interfaceIndex(n.ID)
		if err != nil || nets[index] != "" {
			return nil, nil, errors.New("expected unique interfaces net0 through net31")
		}
		bridge, err := choose("bridge", n.Bridge, available)
		if err != nil {
			return nil, nil, err
		}
		if n.Name == "" {
			n.Name = fmt.Sprintf("eth%d", index)
		}
		n.Bridge = bridge
		parts, err := n.settings()
		if err != nil {
			return nil, nil, err
		}
		specs[n.ID] = parts
		nets[index] = parts.encode()
		bridges = append(bridges, bridge)
	}
	return nets, bridges, uniqueInterfaces(specs)
}

func interfaceIndex(id string) (int, error) {
	i, err := strconv.Atoi(strings.TrimPrefix(id, "net"))
	if err != nil || i < 0 || i > 31 || id != "net"+strconv.Itoa(i) {
		return 0, errors.New("expected net0 through net31")
	}
	return i, nil
}

type netFields map[string]string

func (n network) settings() (netFields, error) {
	if n.Name != "" && !ifaceName.MatchString(n.Name) || n.Bridge != "" && !ifaceName.MatchString(n.Bridge) ||
		n.Tag != nil && (*n.Tag < 1 || *n.Tag > 4094) || n.MTU != nil && (*n.MTU < 64 || *n.MTU > 65535) ||
		n.Rate != nil && *n.Rate < 0 {
		return nil, errors.New("invalid network settings")
	}
	parts := netFields{}
	if n.Name != "" {
		parts["name"] = n.Name
	}
	if n.Bridge != "" {
		parts["bridge"] = n.Bridge
	}
	for _, addr := range []struct{ suffix, ip, gw string }{{"", n.IP, n.GW}, {"6", n.IP6, n.GW6}} {
		v4 := addr.suffix == ""
		if addr.ip != "" {
			if addr.ip != "dhcp" && addr.ip != "manual" && (v4 || addr.ip != "auto") {
				prefix, err := netip.ParsePrefix(addr.ip)
				if err != nil || prefix.Addr().Is4() != v4 {
					return nil, errors.New("expected an IP prefix of the correct family")
				}
			}
			parts["ip"+addr.suffix] = addr.ip
		}
		if addr.gw != "" {
			ip, err := netip.ParseAddr(addr.gw)
			if err != nil || ip.Zone() != "" || ip.Is4() != v4 {
				return nil, errors.New("invalid gateway")
			}
			parts["gw"+addr.suffix] = addr.gw
		}
	}
	if n.Tag != nil {
		parts["tag"] = strconv.Itoa(*n.Tag)
	}
	if n.MTU != nil {
		parts["mtu"] = strconv.Itoa(*n.MTU)
	}
	if n.Rate != nil {
		parts["rate"] = strconv.FormatFloat(*n.Rate, 'f', -1, 64)
	}
	if n.MAC != "" {
		mac, err := net.ParseMAC(n.MAC)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 {
			return nil, errors.New("invalid MAC address")
		}
		parts["hwaddr"] = mac.String()
	}
	if n.Firewall != nil {
		flag := "0"
		if *n.Firewall {
			flag = "1"
		}
		parts["firewall"] = flag
	}

	return parts, nil
}

// Retain PVE options outside our public schema when replacing a netN string.
func netProperties(spec string) (netFields, error) {
	values := netFields{}
	for part := range strings.SplitSeq(spec, ",") {
		key, v, ok := strings.Cut(part, "=")
		if !ok || key == "" || v == "" || values[key] != "" {
			return nil, errors.New("invalid interface configuration")
		}
		if key == "hwaddr" {
			v = strings.ToLower(v)
		}
		values[key] = v
	}
	return values, nil
}

func (fields netFields) encode() string {
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		parts = append(parts, key+"="+fields[key])
	}
	return strings.Join(parts, ",")
}

// PVE can generate a MAC and add the default veth type on creation.
func (want netFields) matches(actual netFields) bool {
	for key, v := range want {
		if actual[key] != v {
			return false
		}
	}
	for key, v := range actual {
		if _, ok := want[key]; !ok && key != "hwaddr" && !(key == "type" && v == "veth") {
			return false
		}
	}
	return true
}

// Clones and restored guests must not reuse the source MAC.
func (old netFields) regenerated(actual netFields) bool {
	mac := actual["hwaddr"]
	if mac == "" || strings.EqualFold(old["hwaddr"], mac) {
		return false
	}
	want := maps.Clone(old)
	want["hwaddr"] = mac
	return want.matches(actual)
}

func (f netFields) network(id string) (network, error) {
	n := network{ID: id, Name: f["name"], Bridge: f["bridge"], IP: f["ip"], IP6: f["ip6"], GW: f["gw"], GW6: f["gw6"], MAC: f["hwaddr"]}
	invalid := errors.New("invalid interface configuration")
	for k, dst := range map[string]**int{"tag": &n.Tag, "mtu": &n.MTU} {
		if raw := f[k]; raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil {
				return network{}, invalid
			}
			*dst = &v
		}
	}
	if raw := f["rate"]; raw != "" {
		rate, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(rate) || math.IsInf(rate, 0) {
			return network{}, invalid
		}
		n.Rate = &rate
	}
	if raw := f["firewall"]; raw != "" {
		flag, err := strconv.ParseBool(raw)
		if err != nil {
			return network{}, invalid
		}
		n.Firewall = &flag
	}
	if _, err := n.settings(); err != nil || n.Name == "" {
		return network{}, invalid
	}
	return n, nil
}

func uniqueInterfaces(specs map[string]netFields) error {
	names, macs := map[string]bool{}, map[string]bool{}
	for _, spec := range specs {
		name, mac := spec["name"], spec["hwaddr"]
		if name == "" || names[name] || mac != "" && macs[mac] {
			return errors.New("network interfaces require unique names and MACs")
		}
		names[name], macs[mac] = true, true
	}
	return nil
}
