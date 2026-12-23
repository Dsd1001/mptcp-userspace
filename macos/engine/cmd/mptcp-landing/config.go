package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"mptcp-desktop/engine/multipath"
)

const configSchema = 2

// Config describes a tunnel Landing: one listener for every client, and the
// destinations those clients may choose by name.
type Config struct {
	SchemaVersion int     `json:"schema_version"`
	Listen        string  `json:"listen"`
	TransportKey  string  `json:"transport_key"`
	MaxSessions   int     `json:"max_sessions"`
	SchedulerMode string  `json:"scheduler_mode,omitempty"`
	Routes        []Route `json:"routes"`
}

// Route maps a name to fixed TCP and, optionally, UDP addresses.
type Route struct {
	Name string `json:"name"`
	TCP  string `json:"tcp"`
	UDP  string `json:"udp,omitempty"`
}

func defaultConfig() (Config, error) {
	key, err := multipath.NewKey()
	return Config{SchemaVersion: configSchema, Listen: "0.0.0.0:24001", TransportKey: key, MaxSessions: 16, SchedulerMode: string(multipath.SchedulerAuto), Routes: []Route{{Name: "local", TCP: "127.0.0.1:8388", UDP: "127.0.0.1:8388"}}}, err
}

func endpoint(address string, listen bool) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsMulticast() || (!listen && ip.IsUnspecified()) {
		return fmt.Errorf("地址必须为明确的单播 IP:port（监听地址可为 0.0.0.0）：%s", address)
	}
	n, err := strconv.Atoi(port)
	minimum := 1
	if listen {
		minimum = 1024
	}
	if err != nil || n < minimum || n > 65535 {
		return fmt.Errorf("端口不在 %d..65535：%s", minimum, address)
	}
	return nil
}

func (c Config) validate() error {
	if c.SchemaVersion != configSchema {
		return errors.New("2.0 Landing 只接受 schema_version=2 的隧道配置；1.x 配置需要重新填写目的地")
	}
	if _, err := multipath.ParseKey(c.TransportKey); err != nil {
		return err
	}
	if c.MaxSessions < 1 || c.MaxSessions > multipath.MaxServerSessions {
		return fmt.Errorf("max_sessions 必须为 1..%d", multipath.MaxServerSessions)
	}
	if _, err := multipath.ParseSchedulerMode(c.SchedulerMode); err != nil {
		return fmt.Errorf("scheduler_mode: %w", err)
	}
	if err := endpoint(c.Listen, true); err != nil {
		return err
	}
	if len(c.Routes) < 1 || len(c.Routes) > 32 {
		return errors.New("需要 1-32 个目的地")
	}
	listenHost, listenPort, _ := net.SplitHostPort(c.Listen)
	seen := map[string]bool{}
	for _, r := range c.Routes {
		if !multipath.ValidRouteName(r.Name) || seen[r.Name] {
			return fmt.Errorf("目的地名称 %q 无效或重复（小写字母、数字、-、_，最长 %d）", r.Name, multipath.MaxRouteName)
		}
		seen[r.Name] = true
		if err := endpoint(r.TCP, false); err != nil {
			return fmt.Errorf("目的地 %s: %w", r.Name, err)
		}
		if r.UDP != "" {
			if err := endpoint(r.UDP, false); err != nil {
				return fmt.Errorf("目的地 %s 的 UDP: %w", r.Name, err)
			}
		}
		host, port, _ := net.SplitHostPort(r.TCP)
		if port == listenPort && (host == listenHost || net.ParseIP(host).IsLoopback() && net.ParseIP(listenHost).IsUnspecified()) {
			return fmt.Errorf("目的地 %s 指向本隧道自己的监听端口，会形成回环", r.Name)
		}
	}
	return nil
}

func decodeConfig(b []byte) (Config, error) {
	var c Config
	if len(b) > 64<<10 {
		return c, errors.New("配置超过 64 KiB")
	}
	var header struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(b, &header); err == nil && header.SchemaVersion != configSchema {
		return c, Config{SchemaVersion: header.SchemaVersion}.validate()
	}
	if err := multipath.DecodeStrictJSON(b, &c); err != nil {
		return c, err
	}
	return c, c.validate()
}

func readConfig(path string) (Config, error) {
	var c Config
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return c, err
	}
	if !info.Mode().IsRegular() || (info.Mode().Perm()&0077 != 0 && !systemdCredentialAllowed(path, info)) {
		return c, errors.New("配置包含传输密钥，必须是权限 0600/0400 的普通文件")
	}
	b, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil {
		return c, err
	}
	return decodeConfig(b)
}
func configBytes(c Config) []byte { b, _ := json.MarshalIndent(c, "", "  "); return append(b, '\n') }
func (c Config) redacted() Config {
	c.TransportKey = "[已隐藏；使用 config --show-key 明确显示]"
	return c
}

func runServer(ctx context.Context, c Config, statusFile string, out io.Writer) error {
	if err := c.validate(); err != nil {
		return err
	}
	routes := make([]multipath.Route, len(c.Routes))
	for i, r := range c.Routes {
		routes[i] = multipath.Route{Name: r.Name, TCP: r.TCP, UDP: r.UDP}
	}
	srv, err := multipath.NewTunnelServer(ctx, c.TransportKey, routes, c.MaxSessions, multipath.SchedulerMode(c.SchedulerMode))
	if err != nil {
		return err
	}
	defer srv.Close()
	listener, err := multipath.PlainListen(ctx, c.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(listener) }()
	if err = notifyReady(); err != nil {
		return err
	}
	mode, _ := multipath.ParseSchedulerMode(c.SchedulerMode)
	fmt.Fprintf(out, "MPTCP Landing %s：隧道监听 %s；%d 个目的地；Scheduler=%s\n", multipath.Version, listener.Addr(), len(routes), mode)
	started := time.Now()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			srv.Close()
			<-stopped
			return nil
		case err := <-stopped:
			return err
		case <-ticker.C:
			if statusFile != "" {
				status := struct {
					Version       string                   `json:"version"`
					SourceID      string                   `json:"source_id"`
					WireProtocol  int                      `json:"wire_protocol"`
					Admission     multipath.AdmissionStats `json:"admission"`
					Updated       string                   `json:"updated"`
					UptimeSeconds int64                    `json:"uptime_seconds"`
					Routes        []multipath.RouteStats   `json:"routes"`
					TCP           []multipath.Stats        `json:"tcp"`
				}{Version: multipath.Version, SourceID: multipath.SourceID, WireProtocol: multipath.WireProtocol, Admission: srv.AdmissionSnapshot(), Updated: time.Now().UTC().Format(time.RFC3339), UptimeSeconds: int64(time.Since(started).Seconds()), Routes: srv.RouteSnapshots(), TCP: srv.Snapshots()}
				b, e := json.MarshalIndent(status, "", "  ")
				if e == nil {
					e = atomicFile(statusFile, append(b, '\n'), 0600)
				}
				if e != nil {
					fmt.Fprintf(out, "状态文件写入失败：%v\n", e)
				}
			}
		}
	}
}

func atomicFile(path string, data []byte, mode os.FileMode) error {
	// The caller preflights managed paths. A temp file stays in the same
	// directory so the rename is atomic on the destination filesystem.
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("拒绝覆盖非普通文件：%s", path)
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".mptcp-tmp-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	if dir, e := os.Open(filepath.Dir(path)); e == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}
