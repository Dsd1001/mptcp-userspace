package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strconv"

	"mptcp-desktop/engine/multipath"
)

const (
	tunnelSchema    = 4
	tunnelKind      = "tunnel"
	maxTunnelConfig = 256 << 10
	maxEntries      = 32
)

// TunnelConfig has two independent parts: the tunnel every entry shares, and
// the landings, one local entry each. Changing a landing never disturbs the
// tunnel or the other entries.
type TunnelConfig struct {
	SchemaVersion int      `json:"schema_version"`
	Kind          string   `json:"kind"`
	ID            string   `json:"id,omitempty"`
	Name          string   `json:"name,omitempty"`
	Tunnel        Tunnel   `json:"tunnel"`
	Landings      Landings `json:"landings"`
	// Local holds the landings added on this device. The remote ones win
	// where both want the same port.
	Local []Entry `json:"local,omitempty"`
}

type Tunnel struct {
	Revision      string  `json:"revision,omitempty"`
	TransportKey  string  `json:"transport_key"`
	SchedulerMode string  `json:"scheduler_mode,omitempty"`
	Relays        []Relay `json:"relays"`
}

type Landings struct {
	Revision string  `json:"revision,omitempty"`
	Entries  []Entry `json:"entries"`
}

// same reports whether a running Session may stay as it is.
func (c Tunnel) same(o Tunnel) bool {
	c.Revision, o.Revision = "", ""
	return reflect.DeepEqual(c, o)
}

// Entry is one local port, for TCP and UDP. Route is the name the Landing knows;
// the address behind it is configured only there. A local entry instead carries
// its Address, which the Landing resolves and connects to.
type Entry struct {
	Route      string `json:"route"`
	Name       string `json:"name,omitempty"`
	ListenPort int    `json:"listen_port"`
	Address    string `json:"address,omitempty"`
	UDP        bool   `json:"udp,omitempty"` // sent for the first 2.0 clients; UDP is always on
}

// target is what the Landing is asked for.
func (e Entry) target() string {
	if e.Address != "" {
		return e.Address
	}
	return e.Route
}

func (e Entry) label() string {
	if e.Name != "" {
		return e.Name
	}
	return e.target()
}

func (e Entry) address() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(e.ListenPort)) }

func readTunnel(data []byte) (TunnelConfig, error) {
	var c TunnelConfig
	if len(data) > maxTunnelConfig {
		return c, errors.New("配置过大")
	}
	var header struct {
		SchemaVersion int    `json:"schema_version"`
		Kind          string `json:"kind"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return c, fmt.Errorf("配置不是有效的 JSON：%w", err)
	}
	if header.SchemaVersion != tunnelSchema || header.Kind != tunnelKind {
		return c, errors.New("不是隧道配置（需要 schema_version=4、kind=tunnel）")
	}
	if err := multipath.DecodeStrictJSON(data, &c); err != nil {
		return c, err
	}
	return c, c.validate()
}

func (c Tunnel) scheduler() (multipath.SchedulerMode, error) {
	if c.SchedulerMode == "" {
		return multipath.SchedulerWeighted, nil
	}
	return multipath.ParseSchedulerMode(c.SchedulerMode)
}

func (c Tunnel) capacities() ([]multipath.PathCapacity, error) {
	mode, err := c.scheduler()
	if err != nil || mode != multipath.SchedulerWeighted {
		return nil, err
	}
	out := make([]multipath.PathCapacity, len(c.Relays))
	for i, r := range c.Relays {
		if r.DownloadMbps == nil {
			return nil, fmt.Errorf("Relay %d 需要填写下行 Mbps", i+1)
		}
		out[i].DownloadMbps = *r.DownloadMbps
		if r.UploadMbps != nil {
			if *r.UploadMbps == 0 {
				return nil, fmt.Errorf("Relay %d 上行 Mbps 留空表示自动估算，不能填 0", i+1)
			}
			out[i].UploadMbps = *r.UploadMbps
		}
		if err := multipath.ValidatePathCapacity(out[i]); err != nil {
			return nil, fmt.Errorf("Relay %d: %w", i+1, err)
		}
	}
	return out, nil
}

func (c TunnelConfig) validate() error {
	if len(c.ID) > 128 || len(c.Name) > 128 || len(c.Tunnel.Revision) > 128 || len(c.Landings.Revision) > 128 {
		return errors.New("隧道标识、名称或版本过长")
	}
	if _, err := multipath.ParseKey(c.Tunnel.TransportKey); err != nil {
		return err
	}
	if len(c.Tunnel.Relays) < 1 || len(c.Tunnel.Relays) > multipath.MaxCarriers {
		return fmt.Errorf("需要 1-%d 台 Relay", multipath.MaxCarriers)
	}
	relays := map[string]bool{}
	for i, r := range c.Tunnel.Relays {
		ip := net.ParseIP(r.Host)
		id := r.address()
		if ip == nil || ip.To4() == nil || ip.IsUnspecified() || ip.IsMulticast() || r.Port < 1 || r.Port > 65535 {
			return fmt.Errorf("Relay %d 需要有效的 IPv4 和端口", i+1)
		}
		if relays[id] {
			return fmt.Errorf("Relay %s 重复", id)
		}
		relays[id] = true
	}
	if _, err := c.Tunnel.capacities(); err != nil {
		return err
	}
	if len(c.Landings.Entries) > maxEntries || len(c.Local) > maxEntries {
		return fmt.Errorf("远端落地和本地落地各最多 %d 个", maxEntries)
	}
	routes := map[string]bool{}
	if err := validateEntries(c.Landings.Entries, false, relays, routes); err != nil {
		return err
	}
	return validateEntries(c.Local, true, relays, routes)
}

func validateEntries(entries []Entry, local bool, relays, routes map[string]bool) error {
	ports := map[int]bool{}
	for _, e := range entries {
		if !multipath.ValidRouteName(e.Route) || routes[e.Route] {
			return fmt.Errorf("入口 %q 的目的地名称无效或重复（小写字母、数字、-、_，最长 %d）", e.Route, multipath.MaxRouteName)
		}
		if len(e.Name) > 128 {
			return fmt.Errorf("入口 %s 的名称过长", e.Route)
		}
		if e.ListenPort < 1024 || e.ListenPort > 65535 || ports[e.ListenPort] {
			return fmt.Errorf("入口 %s 的本地端口必须为 1024-65535 且不重复", e.label())
		}
		if relays[e.address()] {
			return fmt.Errorf("Relay 不能指向本地入口 %s", e.address())
		}
		if !local && e.Address != "" {
			return fmt.Errorf("远端落地 %s 不能自带目标地址", e.label())
		}
		if local {
			if multipath.ValidCustomTarget(e.Address) != nil {
				return fmt.Errorf("目标地址 %s 无效，需要 IP 或完整域名加端口", e.Address)
			}
		}
		routes[e.Route], ports[e.ListenPort] = true, true
	}
	return nil
}

// entries lists what to open, and the local landings left out because a remote
// landing uses their port.
func (c TunnelConfig) entries() (open, blocked []Entry) {
	ports := map[int]bool{}
	for _, e := range c.Landings.Entries {
		ports[e.ListenPort] = true
		open = append(open, e)
	}
	for _, e := range c.Local {
		if ports[e.ListenPort] {
			blocked = append(blocked, e)
		} else {
			open = append(open, e)
		}
	}
	return open, blocked
}

func (c TunnelConfig) selectEntries(names []string) (TunnelConfig, error) {
	if len(names) == 0 {
		return c, nil
	}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	pick := func(entries []Entry) (out []Entry) {
		for _, e := range entries {
			if want[e.Route] {
				out = append(out, e)
				delete(want, e.Route)
			}
		}
		return out
	}
	c.Landings.Entries, c.Local = pick(c.Landings.Entries), pick(c.Local)
	for n := range want {
		return c, fmt.Errorf("隧道没有入口 %q", n)
	}
	return c, nil
}

func (r Relay) address() string { return net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) }
