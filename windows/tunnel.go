package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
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
	Local []landingEntry `json:"local,omitempty"` // only in what the engine receives
}

type landingEntry struct {
	Route      string `json:"route"`
	Name       string `json:"name,omitempty"`
	ListenPort int    `json:"listen_port"`
	Address    string `json:"address,omitempty"` // only a landing added here has one
}

func (e landingEntry) label() string {
	if e.Name != "" {
		return e.Name
	}
	if e.Address != "" {
		return e.Address
	}
	return e.Route
}

// savedTunnel is kept encrypted, so the app starts while Provisioning is down.
type savedTunnel struct {
	Endpoint string       `json:"endpoint,omitempty"`
	Fetched  time.Time    `json:"fetched"`
	Config   tunnelConfig `json:"config"`
}

func parseTunnel(data []byte) (tunnelConfig, error) { return parseDocument(data, "tunnel") }

func parseDocument(data []byte, kind string) (tunnelConfig, error) {
	var c tunnelConfig
	d := json.NewDecoder(bytes.NewReader(data))
	if err := d.Decode(&c); err != nil {
		return c, errors.New("配置不是有效的 JSON")
	}
	if c.SchemaVersion != 4 || c.Kind != kind {
		return c, errors.New("不是所需的配置；如果用的是同步地址，请检查两个地址是否填反")
	}
	c.Local = nil
	if c.Landings.Entries == nil {
		c.Landings.Entries = []landingEntry{}
	}
	return c, nil
}

func (c tunnelConfig) revision() string {
	return c.Tunnel.Revision + "-" + c.Landings.Revision
}

// engineInput leaves out the landings this device has switched off.
func (c tunnelConfig) engineInput(local []landingEntry, disabled []string) ([]byte, error) {
	c.Landings.Entries = enabledEntries(c.Landings.Entries, disabled)
	c.Local = enabledEntries(local, disabled)
	return json.Marshal(c)
}

func enabledEntries(entries []landingEntry, disabled []string) []landingEntry {
	out := []landingEntry{}
	for _, e := range entries {
		if !slices.Contains(disabled, e.Route) {
			out = append(out, e)
		}
	}
	return out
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
	for _, e := range slices.Concat(saved.Config.Landings.Entries, a.settings.LocalLandings) {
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
	data, err := a.saved.Config.engineInput(a.settings.LocalLandings, a.settings.DisabledRoutes)
	if err != nil {
		return err
	}
	if _, err = a.engineInput.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("新配置未能送达 Engine，请重启转发: %w", err)
	}
	return nil
}

// endpointLocked is the stored pair of URLs, or empty.
func (a *App) endpointLocked() string {
	stored, _ := unprotectString(a.settings.ProvisioningCipher)
	if parseProvisioningURLs(stored) == (provisioningURLs{}) {
		return ""
	}
	return stored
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
	if saved.Endpoint != a.endpointLocked() {
		return
	}
	a.saved, a.fromCache = &saved, true
}

func (a *App) refreshTunnelViewLocked() {
	endpoint := a.endpointLocked()
	urls := parseProvisioningURLs(endpoint)
	v := TunnelView{Configured: endpoint != "" || a.saved != nil, DisplayTunnelURL: displayProvisioningEndpoint(urls.Tunnel), DisplayLandingURL: displayProvisioningEndpoint(urls.Landing), Status: "未配置", Entries: []EntryView{}, Local: []EntryView{}, LineLimits: []float64{}}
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
		for _, r := range c.Tunnel.Relays {
			limit := 0.0
			if r.DownloadMbps != nil {
				limit = *r.DownloadMbps * 1e6 / 8
			}
			v.LineLimits = append(v.LineLimits, limit)
		}
		v.Entries = a.entryViewsLocked(c.Landings.Entries)
	}
	v.Local = a.entryViewsLocked(a.settings.LocalLandings)
	for i, l := range v.Local {
		v.Local[i].Conflict = l.Enabled && slices.ContainsFunc(v.Entries, func(e EntryView) bool { return e.Enabled && e.ListenPort == l.ListenPort })
	}
	a.state.Tunnel = v
}

func (a *App) entryViewsLocked(entries []landingEntry) []EntryView {
	out := []EntryView{}
	for _, e := range entries {
		out = append(out, EntryView{Route: e.Route, Name: e.label(), ListenPort: e.ListenPort, Address: e.Address, Enabled: !slices.Contains(a.settings.DisabledRoutes, e.Route)})
	}
	return out
}

// SetProvisioningURLs stores the tunnel and landing URLs. An empty one keeps
// the stored value, so either can be replaced alone.
func (a *App) SetProvisioningURLs(tunnelURL, landingURL string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	previous := a.endpointLocked()
	urls := parseProvisioningURLs(previous)
	for _, f := range []struct {
		label, raw string
		to         *string
	}{{"隧道", tunnelURL, &urls.Tunnel}, {"落地", landingURL, &urls.Landing}} {
		if strings.TrimSpace(f.raw) == "" {
			if *f.to == "" {
				return fmt.Errorf("还需要填写%s同步地址", f.label)
			}
			continue
		}
		u, err := validateProvisioningURL(f.raw)
		if err != nil {
			return fmt.Errorf("%s同步地址：%w", f.label, err)
		}
		*f.to = u.String()
	}
	data, err := json.Marshal(urls)
	if err != nil {
		return err
	}
	if string(data) == previous {
		return nil
	}
	cipher, err := protectString(string(data))
	if err != nil {
		return err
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
		due := (first || a.state.Running || a.state.Busy) && a.endpointLocked() != ""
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
	cipher, endpoint := a.settings.ProvisioningCipher, a.endpointLocked()
	if !quiet {
		a.state.Tunnel.Status = "正在同步…"
	}
	a.mu.Unlock()
	a.emitState()
	var err error
	if endpoint == "" {
		err = errors.New("还没有填写同步地址")
	}
	var c tunnelConfig
	if err == nil {
		c, err = fetchTunnel(parseProvisioningURLs(endpoint))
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
		a.state.Tunnel.SyncFailed = true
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
	a.settings.ProvisioningCipher, a.settings.TunnelCipher = "", ""
	// The landings of this device stay.
	a.settings.DisabledRoutes = slices.DeleteFunc(a.settings.DisabledRoutes, func(r string) bool { return !hasRoute(a.settings.LocalLandings, r) })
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
	if !hasRoute(a.settings.LocalLandings, route) && (a.saved == nil || !hasRoute(a.saved.Config.Landings.Entries, route)) {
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

func hasRoute(entries []landingEntry, route string) bool {
	return slices.ContainsFunc(entries, func(e landingEntry) bool { return e.Route == route })
}

// SaveLocalLanding adds a landing to this device only, or changes the one with
// the given route. The tunnel exit connects to host:targetPort.
func (a *App) SaveLocalLanding(route, name string, port int, host string, targetPort int) error {
	if port < 1024 || port > 65535 {
		return errors.New("本地端口需要在 1024-65535 之间")
	}
	if targetPort < 1 || targetPort > 65535 {
		return errors.New("目标端口需要在 1-65535 之间")
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return errors.New("请填写目标地址")
	}
	entry := landingEntry{Route: route, Name: strings.TrimSpace(name), ListenPort: port, Address: net.JoinHostPort(host, strconv.Itoa(targetPort))}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.saved == nil {
		return errors.New("请先完成配置同步")
	}
	next := slices.Clone(a.settings.LocalLandings)
	for _, e := range slices.Concat(a.saved.Config.Landings.Entries, next) {
		if e.Route != route && e.ListenPort == port {
			return fmt.Errorf("本地端口 %d 已被「%s」使用", port, e.label())
		}
	}
	if i := slices.IndexFunc(next, func(e landingEntry) bool { return e.Route == route }); i >= 0 {
		next[i] = entry
	} else {
		id := make([]byte, 4)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		entry.Route = "local-" + hex.EncodeToString(id)
		next = append(next, entry)
	}
	candidate := a.saved.Config
	candidate.Local = next
	if err := checkTunnel(candidate); err != nil {
		return err
	}
	return a.storeLocalLocked(next)
}

func (a *App) RemoveLocalLanding(route string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.settings.DisabledRoutes = slices.DeleteFunc(a.settings.DisabledRoutes, func(r string) bool { return r == route })
	return a.storeLocalLocked(slices.DeleteFunc(slices.Clone(a.settings.LocalLandings), func(e landingEntry) bool { return e.Route == route }))
}

func (a *App) storeLocalLocked(next []landingEntry) error {
	settings := a.settings
	settings.LocalLandings = next
	if err := saveSettings(settings); err != nil {
		return err
	}
	a.settings = settings
	failed, status := a.state.Tunnel.SyncFailed, a.state.Tunnel.Status
	a.refreshTunnelViewLocked()
	a.state.Tunnel.SyncFailed, a.state.Tunnel.Status = failed, status
	go a.emitState()
	return a.pushConfigLocked()
}
