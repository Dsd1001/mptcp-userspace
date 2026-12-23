package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mptcp-desktop/engine/multipath"
	"mptcp-desktop/engine/provision"
)

const configSchema = 2

// Config describes a tunnel Landing: one listener for every client. The key and
// the destinations those clients may choose by name come either from this file
// or, with ProvisionURL, from an MPX Provisioning server.
type Config struct {
	SchemaVersion int     `json:"schema_version"`
	Listen        string  `json:"listen"`
	ProvisionURL  string  `json:"provision_url,omitempty"`
	TransportKey  string  `json:"transport_key,omitempty"`
	MaxSessions   int     `json:"max_sessions"`
	SchedulerMode string  `json:"scheduler_mode,omitempty"`
	Routes        []Route `json:"routes,omitempty"`
}

// Route maps a name to one destination, "IP:port" or "domain:port". UDP goes to
// the same place unless it is given separately.
type Route struct {
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	TCP   string `json:"tcp"`
	UDP   string `json:"udp,omitempty"`
}

func defaultConfig() (Config, error) {
	key, err := multipath.NewKey()
	return Config{SchemaVersion: configSchema, Listen: "0.0.0.0:24001", TransportKey: key, MaxSessions: 32, SchedulerMode: string(multipath.SchedulerAuto), Routes: []Route{{Name: "local", TCP: "127.0.0.1:8388", UDP: "127.0.0.1:8388"}}}, err
}

func listenAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsMulticast() {
		return fmt.Errorf("监听地址必须为 IP:端口（可用 0.0.0.0）：%s", address)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1024 || n > 65535 {
		return fmt.Errorf("监听端口不在 1024..65535：%s", address)
	}
	return nil
}

func validateRoutes(routes []Route, listen string) error {
	if len(routes) > 32 {
		return errors.New("最多 32 个目的地")
	}
	listenHost, listenPort, _ := net.SplitHostPort(listen)
	seen := map[string]bool{}
	for _, r := range routes {
		if !multipath.ValidRouteName(r.Name) || seen[r.Name] {
			return fmt.Errorf("目的地名称 %q 无效或重复（小写字母、数字、-、_，最长 %d）", r.Name, multipath.MaxRouteName)
		}
		seen[r.Name] = true
		if err := multipath.ValidDestination(r.TCP); err != nil {
			return fmt.Errorf("目的地 %s 需要 IP:端口 或 域名:端口：%w", r.label(), err)
		}
		if r.UDP != "" {
			if err := multipath.ValidDestination(r.UDP); err != nil {
				return fmt.Errorf("目的地 %s 的 UDP 需要 IP:端口 或 域名:端口：%w", r.label(), err)
			}
		}
		host, port, _ := net.SplitHostPort(r.TCP)
		local := host == "localhost" || net.ParseIP(host).IsLoopback()
		if port == listenPort && (host == listenHost || local && net.ParseIP(listenHost).IsUnspecified()) {
			return fmt.Errorf("目的地 %s 指向本隧道自己的监听端口，会形成回环", r.label())
		}
	}
	return nil
}

func (r Route) udp() string {
	if r.UDP != "" {
		return r.UDP
	}
	return r.TCP
}

func (r Route) label() string {
	if r.Label != "" {
		return r.Label
	}
	return r.Name
}

func (c Config) validate() error {
	if c.SchemaVersion != configSchema {
		return errors.New("只接受 schema_version=2 的隧道 Landing 配置")
	}
	if c.MaxSessions < 1 || c.MaxSessions > multipath.MaxServerSessions {
		return fmt.Errorf("max_sessions 必须为 1..%d", multipath.MaxServerSessions)
	}
	if _, err := multipath.ParseSchedulerMode(c.SchedulerMode); err != nil {
		return fmt.Errorf("scheduler_mode: %w", err)
	}
	if err := listenAddress(c.Listen); err != nil {
		return err
	}
	if c.ProvisionURL != "" {
		if c.TransportKey != "" || len(c.Routes) > 0 {
			return errors.New("使用 provision_url 时，密钥和目的地都由 Provision 下发，不能再写在本地")
		}
		_, err := provision.ValidateURL(c.ProvisionURL)
		return err
	}
	if _, err := multipath.ParseKey(c.TransportKey); err != nil {
		return err
	}
	if len(c.Routes) == 0 {
		return errors.New("至少需要一个目的地")
	}
	return validateRoutes(c.Routes, c.Listen)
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
	const hidden = "[已隐藏；使用 config --show-key 明确显示]"
	if c.TransportKey != "" {
		c.TransportKey = hidden
	}
	if i := strings.LastIndex(c.ProvisionURL, "/"); i > 0 {
		c.ProvisionURL = c.ProvisionURL[:i+1] + hidden
	}
	return c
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
