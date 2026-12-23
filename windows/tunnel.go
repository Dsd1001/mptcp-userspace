package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// tunnelConfig is the 2.0 configuration: the shared tunnel, and the landings
// behind it. The engine is the authority on whether it is valid.
type tunnelConfig struct {
	SchemaVersion int    `json:"schema_version"`
	Kind          string `json:"kind"`
	ID            string `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	Tunnel        struct {
		Revision      string  `json:"revision,omitempty"`
		TransportKey  string  `json:"transport_key"`
		SchedulerMode string  `json:"scheduler_mode,omitempty"`
		Relays        []Relay `json:"relays"`
	} `json:"tunnel"`
	Landings struct {
		Revision string         `json:"revision,omitempty"`
		Entries  []landingEntry `json:"entries"`
	} `json:"landings"`
}

type landingEntry struct {
	Route      string `json:"route"`
	Name       string `json:"name,omitempty"`
	ListenPort int    `json:"listen_port"`
	UDP        bool   `json:"udp,omitempty"`
}

func (e landingEntry) label() string {
	if e.Name != "" {
		return e.Name
	}
	return e.Route
}

// savedTunnel is kept encrypted, so the app starts while Provisioning is down.
type savedTunnel struct {
	Endpoint string       `json:"endpoint,omitempty"`
	Fetched  time.Time    `json:"fetched"`
	Config   tunnelConfig `json:"config"`
}

func parseTunnel(data []byte) (tunnelConfig, error) {
	var c tunnelConfig
	d := json.NewDecoder(bytes.NewReader(data))
	if err := d.Decode(&c); err != nil {
		return c, errors.New("配置不是有效的 JSON")
	}
	if c.SchemaVersion != 4 || c.Kind != "tunnel" {
		return c, errors.New("这是 1.x 的配置。2.0 需要使用 Provision「隧道」页的设备同步地址")
	}
	if c.Landings.Entries == nil {
		c.Landings.Entries = []landingEntry{}
	}
	return c, nil
}

func (c tunnelConfig) revision() string {
	return c.Tunnel.Revision + "-" + c.Landings.Revision
}

// engineInput leaves out the landings this device has switched off.
func (c tunnelConfig) engineInput(disabled []string) ([]byte, error) {
	off := map[string]bool{}
	for _, r := range disabled {
		off[r] = true
	}
	entries := []landingEntry{}
	for _, e := range c.Landings.Entries {
		if !off[e.Route] {
			entries = append(entries, e)
		}
	}
	c.Landings.Entries = entries
	return json.Marshal(c)
}

func checkTunnel(c tunnelConfig) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = runEngineOneShot("validate", data)
	return err
}

// adoptLocked stores a checked configuration and hands it to a running engine.
func (a *App) adoptLocked(saved savedTunnel) error {
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	cipher, err := protectString(string(raw))
	if err != nil {
		return err
	}
	next := a.settings
	next.TunnelCipher = cipher
	// Forget choices about landings that no longer exist.
	next.DisabledRoutes = nil
	for _, e := range saved.Config.Landings.Entries {
		for _, r := range a.settings.DisabledRoutes {
			if r == e.Route {
				next.DisabledRoutes = append(next.DisabledRoutes, r)
			}
		}
	}
	if err := saveSettings(next); err != nil {
		return err
	}
	a.settings = next
	a.saved, a.fromCache = &saved, false
	a.refreshTunnelViewLocked()
	return a.pushConfigLocked()
}

// pushConfigLocked updates the running engine in place. Landings change without
// touching the tunnel; a changed tunnel reconnects once.
func (a *App) pushConfigLocked() error {
	if a.engineInput == nil || a.saved == nil {
		return nil
	}
	data, err := a.saved.Config.engineInput(a.settings.DisabledRoutes)
	if err != nil {
		return err
	}
	if _, err = a.engineInput.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("新配置未能送达 Engine，请重启转发: %w", err)
	}
	return nil
}

func (a *App) loadTunnelLocked() {
	text, err := unprotectString(a.settings.TunnelCipher)
	if err != nil {
		a.appendLogLocked("已保存的配置无法解密：" + err.Error())
		return
	}
	if text == "" {
		return
	}
	var saved savedTunnel
	if json.Unmarshal([]byte(text), &saved) != nil || saved.Config.Kind != "tunnel" {
		return
	}
	endpoint, _ := unprotectString(a.settings.ProvisioningCipher)
	if saved.Endpoint != endpoint {
		return
	}
	a.saved, a.fromCache = &saved, true
}

func (a *App) refreshTunnelViewLocked() {
	endpoint, _ := unprotectString(a.settings.ProvisioningCipher)
	v := TunnelView{Configured: endpoint != "" || a.saved != nil, DisplayEndpoint: displayProvisioningEndpoint(endpoint), Status: "未配置", Entries: []EntryView{}}
	if endpoint != "" {
		v.Status = "等待同步"
	}
	if a.saved != nil {
		c := a.saved.Config
		v.Loaded, v.Name = true, c.Name
		v.TunnelRevision, v.LandingRevision = c.Tunnel.Revision, c.Landings.Revision
		v.SchedulerMode, v.RelayCount = c.Tunnel.SchedulerMode, len(c.Tunnel.Relays)
		v.FetchedAt = a.saved.Fetched.Local().Format("2006-01-02 15:04:05")
		switch {
		case endpoint == "":
			v.Status = "来自导入的文件"
		case a.fromCache:
			v.Status = "使用上次同步的配置"
		default:
			v.Status = "已同步"
		}
		off := map[string]bool{}
		for _, r := range a.settings.DisabledRoutes {
			off[r] = true
		}
		for _, e := range c.Landings.Entries {
			v.Entries = append(v.Entries, EntryView{Route: e.Route, Name: e.label(), ListenPort: e.ListenPort, UDP: e.UDP, Enabled: !off[e.Route]})
		}
	}
	a.state.Tunnel = v
}

func (a *App) SetProvisioningURL(raw string) error {
	endpoint, err := validateProvisioningURL(raw)
	if err != nil {
		return err
	}
	cipher, err := protectString(endpoint.String())
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if previous, _ := unprotectString(a.settings.ProvisioningCipher); previous == endpoint.String() {
		return nil
	}
	next := a.settings
	next.ProvisioningCipher = cipher
	if err := saveSettings(next); err != nil {
		return err
	}
	// The running engine keeps its configuration until the first sync succeeds.
	a.settings = next
	a.state.Problem = ""
	a.appendLogLocked("同步地址已保存")
	a.refreshTunnelViewLocked()
	a.state.Tunnel.Status = "等待同步"
	go a.emitState()
	return nil
}

func (a *App) SyncProvisioning() error { return a.sync(false) }

const refreshEvery = time.Minute

// refreshLoop follows the Provisioning server while forwarding.
func (a *App) refreshLoop(ctx context.Context) {
	ticker := time.NewTicker(refreshEvery)
	defer ticker.Stop()
	for first := true; ; first = false {
		a.mu.Lock()
		due := (first || a.state.Running || a.state.Busy) && a.settings.ProvisioningCipher != ""
		a.mu.Unlock()
		if due {
			_ = a.sync(true)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sync fetches the configuration. A quiet sync is the regular check: it reports
// only a change, and a failure keeps the current configuration in use without
// raising an alert.
func (a *App) sync(quiet bool) error {
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	a.mu.Lock()
	cipher := a.settings.ProvisioningCipher
	if !quiet {
		a.state.Tunnel.Status = "正在同步…"
	}
	a.mu.Unlock()
	a.emitState()
	endpoint, err := unprotectString(cipher)
	if err == nil && endpoint == "" {
		err = errors.New("还没有填写同步地址")
	}
	var c tunnelConfig
	if err == nil {
		c, err = fetchTunnel(endpoint)
	}
	a.mu.Lock()
	changed := a.saved == nil || !reflect.DeepEqual(a.saved.Config, c)
	a.mu.Unlock()
	if err == nil && changed {
		err = checkTunnel(c)
	}
	a.mu.Lock()
	if err == nil && a.settings.ProvisioningCipher != cipher {
		err = errors.New("同步地址刚被修改，请重新同步")
	}
	if err == nil {
		saved := savedTunnel{Endpoint: endpoint, Fetched: time.Now().UTC(), Config: c}
		if changed || a.saved.Endpoint != endpoint {
			err = a.adoptLocked(saved)
		} else {
			a.saved, a.fromCache = &saved, false
			a.refreshTunnelViewLocked()
		}
	}
	switch {
	case err != nil:
		a.refreshTunnelViewLocked()
		a.state.Tunnel.Status = "同步失败"
		if a.saved != nil {
			a.state.Tunnel.Status = "同步失败，继续使用现有配置"
		}
		if !quiet {
			a.state.Problem = err.Error()
			a.appendLogLocked("同步失败：" + err.Error())
		}
	case changed || !quiet:
		a.state.Problem = ""
		a.appendLogLocked("配置已同步 · 隧道 " + c.Tunnel.Revision + " · 落地 " + c.Landings.Revision)
	}
	a.mu.Unlock()
	a.emitState()
	return err
}

// ImportTunnel uses a configuration file instead of a Provisioning server.
func (a *App) ImportTunnel(text string) error {
	c, err := parseTunnel([]byte(text))
	if err != nil {
		return err
	}
	if err = checkTunnel(c); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	previous := a.settings.ProvisioningCipher
	a.settings.ProvisioningCipher = ""
	if err = a.adoptLocked(savedTunnel{Fetched: time.Now().UTC(), Config: c}); err != nil {
		if a.saved == nil || a.saved.Endpoint != "" {
			a.settings.ProvisioningCipher = previous
		}
		return err
	}
	a.state.Problem = ""
	a.appendLogLocked("配置文件已导入")
	go a.emitState()
	return nil
}

func (a *App) ClearTunnel() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state.Running || a.state.Busy {
		return errors.New("请先停止转发")
	}
	a.settings.ProvisioningCipher, a.settings.TunnelCipher, a.settings.DisabledRoutes = "", "", nil
	a.saved = nil
	if err := saveSettings(a.settings); err != nil {
		return err
	}
	a.refreshTunnelViewLocked()
	go a.emitState()
	return nil
}

// SetLandingEnabled opens or closes one local entry on this device only.
func (a *App) SetLandingEnabled(route string, enabled bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.saved == nil {
		return errors.New("还没有配置")
	}
	known := false
	for _, e := range a.saved.Config.Landings.Entries {
		known = known || e.Route == route
	}
	if !known {
		return errors.New("这个落地已不存在，请重新同步")
	}
	next := []string{}
	for _, r := range a.settings.DisabledRoutes {
		if r != route {
			next = append(next, r)
		}
	}
	if !enabled {
		next = append(next, route)
	}
	a.settings.DisabledRoutes = next
	if err := saveSettings(a.settings); err != nil {
		return err
	}
	a.refreshTunnelViewLocked()
	go a.emitState()
	return a.pushConfigLocked()
}
