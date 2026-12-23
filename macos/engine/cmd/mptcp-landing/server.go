package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"mptcp-desktop/engine/multipath"
	"mptcp-desktop/engine/provision"
)

// exitConfig is what Provisioning sends to the tunnel exit. Clients never
// receive the destinations.
type exitConfig struct {
	SchemaVersion int     `json:"schema_version"`
	Kind          string  `json:"kind"`
	Revision      string  `json:"revision"`
	TransportKey  string  `json:"transport_key"`
	Routes        []Route `json:"routes"`
}

func decodeExit(data []byte, listen string) (exitConfig, error) {
	var e exitConfig
	if err := multipath.DecodeStrictJSON(data, &e); err != nil {
		return e, err
	}
	if e.SchemaVersion != 1 || e.Kind != "tunnel_exit" {
		return e, errors.New("这不是隧道出口的同步地址，请使用 Provision 里「出口同步地址」")
	}
	if _, err := multipath.ParseKey(e.TransportKey); err != nil {
		return e, err
	}
	return e, validateRoutes(e.Routes, listen)
}

func fetchExit(ctx context.Context, c Config) (exitConfig, error) {
	data, err := provision.Fetch(ctx, c.ProvisionURL)
	if err != nil {
		return exitConfig{}, err
	}
	return decodeExit(data, c.Listen)
}

// The last good configuration is kept so that the Landing starts, and keeps
// running, while Provisioning is unreachable. It is bound to its URL.
type exitCache struct {
	Source string     `json:"source"`
	Config exitConfig `json:"config"`
}

func cachePath() string {
	dir := os.Getenv("STATE_DIRECTORY")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "provision.json")
}

func sourceID(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:8])
}

func loadCache(path string, c Config) (exitConfig, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return exitConfig{}, false
	}
	var cached exitCache
	if json.Unmarshal(raw, &cached) != nil || cached.Source != sourceID(c.ProvisionURL) {
		return exitConfig{}, false
	}
	b, _ := json.Marshal(cached.Config)
	e, err := decodeExit(b, c.Listen)
	return e, err == nil
}

func saveCache(path string, c Config, e exitConfig) error {
	b, err := json.Marshal(exitCache{Source: sourceID(c.ProvisionURL), Config: e})
	if err != nil {
		return err
	}
	return atomicFile(path, append(b, '\n'), 0600)
}

type provisionStatus struct {
	Revision string `json:"revision,omitempty"`
	LastSync string `json:"last_sync,omitempty"`
	Error    string `json:"error,omitempty"`
}

type namedRoute struct {
	Label string `json:"label,omitempty"`
	multipath.RouteStats
}

var provisionEvery = 10 * time.Second

// landing runs the tunnel server for whatever configuration is current.
type landing struct {
	c        Config
	out      io.Writer
	srv      *multipath.Server
	listener net.Listener
	stopped  chan error
	key      string
	labels   map[string]string
}

func (l *landing) apply(ctx context.Context, key string, routes []Route) error {
	table := make([]multipath.Route, len(routes))
	labels := map[string]string{}
	for i, r := range routes {
		table[i] = multipath.Route{Name: r.Name, TCP: r.TCP, UDP: r.udp()}
		labels[r.Name] = r.Label
	}
	if l.srv != nil && key == l.key {
		if err := l.srv.SetRoutes(table); err != nil {
			return err
		}
		l.labels = labels
		return nil
	}
	srv, err := multipath.NewTunnelServer(ctx, key, table, l.c.MaxSessions, multipath.SchedulerMode(l.c.SchedulerMode))
	if err != nil {
		return err
	}
	l.close() // a new key replaces every Session
	listener, err := multipath.PlainListen(ctx, l.c.Listen)
	if err != nil {
		srv.Close()
		return err
	}
	multipath.UseCubic(listener)
	l.srv, l.listener, l.key, l.labels, l.stopped = srv, listener, key, labels, make(chan error, 1)
	go func(stopped chan error) { stopped <- srv.Serve(listener) }(l.stopped)
	mode, _ := multipath.ParseSchedulerMode(l.c.SchedulerMode)
	fmt.Fprintf(l.out, "MPTCP Landing %s：隧道监听 %s；%d 个目的地；Scheduler=%s\n", multipath.Version, listener.Addr(), len(routes), mode)
	return nil
}

func (l *landing) close() {
	if l.srv == nil {
		return
	}
	l.srv.Close()
	l.listener.Close()
	<-l.stopped
	l.srv, l.stopped = nil, nil
}

func (l *landing) writeStatus(path string, started time.Time, p *provisionStatus) error {
	status := struct {
		Version       string                   `json:"version"`
		SourceID      string                   `json:"source_id"`
		WireProtocol  int                      `json:"wire_protocol"`
		Provision     *provisionStatus         `json:"provision,omitempty"`
		Admission     multipath.AdmissionStats `json:"admission"`
		Updated       string                   `json:"updated"`
		UptimeSeconds int64                    `json:"uptime_seconds"`
		Routes        []namedRoute             `json:"routes"`
		Custom        multipath.RouteStats     `json:"custom"`
		TCP           []multipath.Stats        `json:"tcp"`
	}{Version: multipath.Version, SourceID: multipath.SourceID, WireProtocol: multipath.WireProtocol, Provision: p, Updated: time.Now().UTC().Format(time.RFC3339), UptimeSeconds: int64(time.Since(started).Seconds()), Routes: []namedRoute{}}
	if l.srv != nil {
		status.Admission, status.TCP = l.srv.AdmissionSnapshot(), l.srv.Snapshots()
		for _, r := range l.srv.RouteSnapshots() {
			status.Routes = append(status.Routes, namedRoute{l.labels[r.Name], r})
		}
		status.Custom = l.srv.CustomSnapshot()
	}
	b, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return err
	}
	return atomicFile(path, append(b, '\n'), 0600)
}

func runServer(ctx context.Context, c Config, statusFile string, out io.Writer) error {
	if err := c.validate(); err != nil {
		return err
	}
	l := &landing{c: c, out: out}
	defer l.close()
	var sync *provisionStatus
	fetched, every := make(chan func()), provisionEvery
	if c.ProvisionURL == "" {
		if err := l.apply(ctx, c.TransportKey, c.Routes); err != nil {
			return err
		}
	} else {
		sync = &provisionStatus{}
		var current exitConfig
		if e, ok := loadCache(cachePath(), c); ok {
			if err := l.apply(ctx, e.TransportKey, e.Routes); err != nil {
				return err
			}
			current, sync.Revision = e, e.Revision
			fmt.Fprintln(out, "已载入上次保存的 Provision 配置。")
		}
		take := func(e exitConfig, err error) {
			if err == nil && !reflect.DeepEqual(e, current) {
				if err = l.apply(ctx, e.TransportKey, e.Routes); err == nil {
					current, sync.Revision = e, e.Revision
					fmt.Fprintf(out, "已应用 Provision 配置 %s：%d 个目的地。\n", e.Revision, len(e.Routes))
					if path := cachePath(); path != "" {
						if err := saveCache(path, c, e); err != nil {
							fmt.Fprintf(out, "本地缓存写入失败：%v\n", err)
						}
					}
				}
			}
			message := ""
			if err != nil {
				message = err.Error()
			} else {
				sync.LastSync = time.Now().UTC().Format(time.RFC3339)
			}
			if message != "" && message != sync.Error {
				fmt.Fprintf(out, "Provision 同步失败，继续使用现有配置：%s\n", message)
			}
			sync.Error = message
		}
		go func() {
			for {
				one, cancel := context.WithTimeout(ctx, 10*time.Second)
				e, err := fetchExit(one, c)
				cancel()
				select {
				case fetched <- func() { take(e, err) }:
				case <-ctx.Done():
					return
				}
				select {
				case <-time.After(every):
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	if err := notifyReady(); err != nil {
		return err
	}
	started := time.Now()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-l.stopped:
			l.stopped <- err // for close
			return err
		case take := <-fetched:
			take()
		case <-ticker.C:
			if statusFile != "" {
				if err := l.writeStatus(statusFile, started, sync); err != nil {
					fmt.Fprintf(out, "状态文件写入失败：%v\n", err)
				}
			}
		}
	}
}
