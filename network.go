package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

type network struct {
	ID       string  `json:"id"`
	Name     string  `json:"name,omitempty"`
	Bridge   string  `json:"bridge,omitempty"`
	IP       string  `json:"ip,omitempty"`
	GW       string  `json:"gw,omitempty"`
	IP6      string  `json:"ip6,omitempty"`
	GW6      string  `json:"gw6,omitempty"`
	Tag      int     `json:"tag,omitempty"`
	MTU      int     `json:"mtu,omitempty"`
	MAC      string  `json:"mac,omitempty"`
	Firewall *bool   `json:"firewall,omitempty"`
	Rate     float64 `json:"rate,omitempty"`
}

var ifaceName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,14}$`)

func resolveNetworks(request []network, available []string) (map[int]string, []string, error) {
	if request == nil {
		request = []network{{ID: "net0", IP: "dhcp"}}
	}
	nets := make(map[int]string, len(request))
	var bridges []string
	for _, n := range request {
		index, err := strconv.Atoi(strings.TrimPrefix(n.ID, "net"))
		if err != nil || index < 0 || index > 31 || n.ID != "net"+strconv.Itoa(index) || nets[index] != "" {
			return nil, nil, errors.New("expected unique interfaces net0 through net31")
		}
		bridge, err := choose("bridge", n.Bridge, available)
		if err != nil {
			return nil, nil, err
		}
		if n.Name == "" {
			n.Name = fmt.Sprintf("eth%d", index)
		}
		if !ifaceName.MatchString(n.Name) || !ifaceName.MatchString(bridge) || n.Tag < 0 || n.Tag > 4094 || n.MTU != 0 && (n.MTU < 64 || n.MTU > 65535) || n.Rate < 0 {
			return nil, nil, errors.New("invalid network settings")
		}
		parts := []string{"name=" + n.Name, "bridge=" + bridge}
		for _, addr := range []struct{ suffix, ip, gw string }{{"", n.IP, n.GW}, {"6", n.IP6, n.GW6}} {
			v4 := addr.suffix == ""
			if addr.ip != "" {
				if addr.ip != "dhcp" && addr.ip != "manual" && (v4 || addr.ip != "auto") {
					prefix, err := netip.ParsePrefix(addr.ip)
					if err != nil || prefix.Addr().Is4() != v4 {
						return nil, nil, errors.New("expected an IP prefix of the correct family")
					}
				}
				parts = append(parts, "ip"+addr.suffix+"="+addr.ip)
			}
			if addr.gw != "" {
				ip, err := netip.ParseAddr(addr.gw)
				if err != nil || ip.Zone() != "" || ip.Is4() != v4 {
					return nil, nil, errors.New("invalid gateway")
				}
				parts = append(parts, "gw"+addr.suffix+"="+addr.gw)
			}
		}
		if n.Tag != 0 {
			parts = append(parts, fmt.Sprintf("tag=%d", n.Tag))
		}
		if n.MTU != 0 {
			parts = append(parts, fmt.Sprintf("mtu=%d", n.MTU))
		}
		if n.Rate != 0 {
			parts = append(parts, "rate="+strconv.FormatFloat(n.Rate, 'f', -1, 64))
		}
		if n.MAC != "" {
			mac, err := net.ParseMAC(n.MAC)
			if err != nil || len(mac) != 6 {
				return nil, nil, errors.New("invalid MAC address")
			}
			parts = append(parts, "hwaddr="+mac.String())
		}
		if n.Firewall != nil {
			flag := "0"
			if *n.Firewall {
				flag = "1"
			}
			parts = append(parts, "firewall="+flag)
		}
		nets[index] = strings.Join(parts, ",")
		bridges = append(bridges, bridge)
	}
	return nets, bridges, nil
}
