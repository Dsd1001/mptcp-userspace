package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"

	"mptcp-desktop/engine/multipath"
)

const (
	tunnelSchema    = 4
	tunnelKind      = "tunnel"
	maxTunnelConfig = 256 << 10
	maxEntries      = 32
)

// TunnelConfig describes one tunnel: a single Session over all Relays to one
// tunnel Landing, and the local entries that share it.
type TunnelConfig struct {
	SchemaVersion int     `json:"schema_version"`
	Kind          string  `json:"kind"`
	ID            string  `json:"id,omitempty"`
	Name          string  `json:"name,omitempty"`
	Revision      string  `json:"revision,omitempty"`
	TransportKey  string  `json:"transport_key"`
	SchedulerMode string  `json:"scheduler_mode,omitempty"`
	Relays        []Relay `json:"relays"`
	Entries       []Entry `json:"entries"`
}

// Entry is one local port. Route is the name the Landing knows; the address
// behind it is configured only there.
type Entry struct {
	Route      string `json:"route"`
	Name       string `json:"name,omitempty"`
	ListenPort int    `json:"listen_port"`
	UDP        bool   `json:"udp,omitempty"`
}

func (e Entry) label() string {
	if e.Name != "" {
		return e.Name
	}
	return e.Route
}

func (e Entry) address() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(e.ListenPort)) }

func decodeStrict(reader io.Reader, limit int64, out any) error {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > limit {
		return errors.New("配置过大")
	}
	return multipath.DecodeStrictJSON(data, out)
}

func readTunnel(reader io.Reader) (TunnelConfig, error) {
	var c TunnelConfig
	data, err := io.ReadAll(io.LimitReader(reader, maxTunnelConfig+1))
	if err != nil {
		return c, err
	}
	if len(data) > maxTunnelConfig {
		return c, errors.New("配置过大")
	}
	var header struct {
		SchemaVersion int    `json:"schema_version"`
		Kind          string `json:"kind"`
	}
	if err = json.Unmarshal(data, &header); err != nil {
		return c, fmt.Errorf("配置不是有效的 JSON：%w", err)
	}
	if header.SchemaVersion != tunnelSchema || header.Kind != tunnelKind {
		return c, errors.New("2.0 只接受隧道配置（schema_version=4、kind=tunnel），1.x 的 Profile/Bundle 需要重新配置")
	}
	if err = multipath.DecodeStrictJSON(data, &c); err != nil {
		return c, err
	}
	return c, c.validate()
}

func (c TunnelConfig) scheduler() (multipath.SchedulerMode, error) {
	if c.SchedulerMode == "" {
		return multipath.SchedulerWeighted, nil
	}
	return multipath.ParseSchedulerMode(c.SchedulerMode)
}

func (c TunnelConfig) capacities() ([]multipath.PathCapacity, error) {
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
	if len(c.ID) > 128 || len(c.Name) > 128 || len(c.Revision) > 128 {
		return errors.New("隧道标识、名称或版本过长")
	}
	if _, err := multipath.ParseKey(c.TransportKey); err != nil {
		return err
	}
	if len(c.Relays) < 1 || len(c.Relays) > multipath.MaxCarriers {
		return fmt.Errorf("需要 1-%d 台 Relay", multipath.MaxCarriers)
	}
	relays := map[string]bool{}
	for i, r := range c.Relays {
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
	if _, err := c.capacities(); err != nil {
		return err
	}
	if len(c.Entries) < 1 || len(c.Entries) > maxEntries {
		return fmt.Errorf("需要 1-%d 个本地入口", maxEntries)
	}
	routes, ports := map[string]bool{}, map[int]bool{}
	for _, e := range c.Entries {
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
		routes[e.Route], ports[e.ListenPort] = true, true
	}
	return nil
}

func (c TunnelConfig) selectEntries(names []string) (TunnelConfig, error) {
	if len(names) == 0 {
		return c, nil
	}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	var out []Entry
	for _, e := range c.Entries {
		if want[e.Route] {
			out = append(out, e)
			delete(want, e.Route)
		}
	}
	for n := range want {
		return c, fmt.Errorf("隧道没有入口 %q", n)
	}
	c.Entries = out
	return c, nil
}

func (r Relay) address() string { return net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) }
