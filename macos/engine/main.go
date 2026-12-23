package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"mptcp-desktop/engine/multipath"
)

type Relay struct {
	Host         string   `json:"host"`
	Port         int      `json:"port"`
	DownloadMbps *float64 `json:"download_mbps,omitempty"`
	UploadMbps   *float64 `json:"upload_mbps,omitempty"`
}
type Event struct {
	Entries            []EntryStatus `json:"entries,omitempty"`
	CapabilityRevision int           `json:"capability_revision,omitempty"`
	RetryAfterSeconds  int           `json:"retry_after_seconds,omitempty"`
	RetryAttempt       int           `json:"retry_attempt,omitempty"`
	multipath.SchedulerStats
	Kind                string                    `json:"kind"`
	Message             string                    `json:"message,omitempty"`
	Paths               int                       `json:"paths"`
	Connections         int64                     `json:"connections"`
	Sent                int64                     `json:"sent"`
	Received            int64                     `json:"received"`
	Mode                string                    `json:"mode,omitempty"`
	PathStats           []multipath.PathStats     `json:"path_stats,omitempty"`
	ReorderBytes        int                       `json:"reorder_bytes,omitempty"`
	ReorderPeak         int                       `json:"reorder_peak,omitempty"`
	PendingBytes        int                       `json:"pending_bytes,omitempty"`
	Retransmits         uint64                    `json:"retransmits,omitempty"`
	Dropped             uint64                    `json:"dropped,omitempty"`
	WindowWaits         uint64                    `json:"window_waits,omitempty"`
	ReceiveCredit       int                       `json:"receive_credit_bytes,omitempty"`
	ReceiveAllocated    int                       `json:"receive_allocated_bytes,omitempty"`
	WindowTarget        int                       `json:"max_stream_window_target,omitempty"`
	StreamAllowance     int                       `json:"stream_allowance_bytes,omitempty"`
	SessionRefillTarget int                       `json:"session_refill_target_bytes,omitempty"`
	ReceivePressure     int                       `json:"receive_pressure_percent,omitempty"`
	CreditRTTMS         float64                   `json:"credit_rtt_ms,omitempty"`
	CreditBaseRTTMS     float64                   `json:"credit_base_rtt_ms,omitempty"`
	DemandStreams       int                       `json:"active_demand_streams,omitempty"`
	BulkStreams         int                       `json:"active_bulk_streams,omitempty"`
	ReadyFrames         int                       `json:"ready_frames,omitempty"`
	Version             string                    `json:"version,omitempty"`
	SourceID            string                    `json:"source_id,omitempty"`
	WireProtocol        int                       `json:"wire_protocol,omitempty"`
	ResourceReason      string                    `json:"resource_reason,omitempty"`
	Resources           *multipath.ResourceStats  `json:"resources,omitempty"`
	Lifecycle           *multipath.LifecycleStats `json:"lifecycle,omitempty"`
}

var eventMu sync.Mutex

func emit(e Event) {
	e.CapabilityRevision = multipath.CapabilityRevision
	eventMu.Lock()
	defer eventMu.Unlock()
	json.NewEncoder(os.Stdout).Encode(e)
}

// ManagedInput names a Provisioning URL. Entries optionally limits which local
// entries are opened.
type ManagedInput struct {
	URL     string   `json:"url"`
	Entries []string `json:"entries,omitempty"`
}

func validateProvisioningURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("Provisioning URL 必须是没有 userinfo/fragment 的绝对 URL")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return nil, errors.New("远程 Provisioning URL 必须使用 HTTPS；HTTP 仅允许 localhost/loopback")
	}
	return u, nil
}

func readManagedInput(reader io.Reader) (ManagedInput, error) {
	var in ManagedInput
	if err := decodeStrict(reader, 16<<10, &in); err != nil {
		return in, err
	}
	_, err := validateProvisioningURL(in.URL)
	return in, err
}

type managedEncryptedEnvelope struct {
	Version int    `json:"v"`
	Nonce   string `json:"n"`
	Data    string `json:"d"`
}

func decryptManagedEnvelope(data []byte, u *url.URL) ([]byte, error) {
	var envelope managedEncryptedEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Version == 0 || envelope.Nonce == "" || envelope.Data == "" {
		return data, nil
	}
	if envelope.Version != 1 {
		return nil, errors.New("Provisioning 加密封装版本不受支持")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) == 0 {
		return nil, errors.New("Provisioning 加密响应缺少 API Secret")
	}
	token := parts[len(parts)-1]
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("Provisioning 加密响应需要有效的 API Secret")
	}
	mac := hmac.New(sha256.New, raw)
	_, _ = mac.Write([]byte("mpx-provision-config-envelope-v1"))
	key := mac.Sum(nil)
	nonce, err := base64.RawURLEncoding.DecodeString(envelope.Nonce)
	if err != nil {
		return nil, errors.New("Provisioning 加密 nonce 无效")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(envelope.Data)
	if err != nil {
		return nil, errors.New("Provisioning 加密 data 无效")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, sealed, []byte("mpx-provision-envelope-v1"))
	if err != nil {
		return nil, errors.New("Provisioning 配置解密失败")
	}
	return plain, nil
}

func fetchManaged(ctx context.Context, rawURL string) (TunnelConfig, error) {
	var c TunnelConfig
	u, err := validateProvisioningURL(rawURL)
	if err != nil {
		return c, err
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("Provisioning API redirects are disabled")
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return c, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	resp, err := client.Do(req)
	if err != nil {
		return c, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return c, fmt.Errorf("Provisioning API HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTunnelConfig+1))
	if err != nil {
		return c, err
	}
	if len(data) == 0 || len(data) > maxTunnelConfig {
		return c, errors.New("Provisioning API 响应为空或过大")
	}
	if data, err = decryptManagedEnvelope(data, u); err != nil {
		return c, err
	}
	return readTunnel(strings.NewReader(string(data)))
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), terminationSignals()...)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin); err != nil && !errors.Is(err, context.Canceled) {
		emit(Event{Kind: "error", Message: err.Error()})
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader) error {
	command := ""
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	switch command {
	case "version":
		emit(Event{Kind: "ready", Version: multipath.Version, SourceID: multipath.SourceID, WireProtocol: multipath.WireProtocol, Message: "mptcp-client " + multipath.Version + " MPX/4 Protocol Version 4 Stable (" + multipath.ProtocolRelease + ") shared tunnel client"})
		return nil
	case "doctor":
		if err := ensureUserspaceFileLimit(); err != nil {
			return err
		}
		emit(Event{Kind: "ready", Message: userspaceEnvironmentMessage()})
		return nil
	case "run", "validate":
		c, err := readTunnel(in)
		if err == nil {
			c, err = c.selectEntries(args)
		}
		if err != nil {
			return err
		}
		if command == "validate" {
			emit(Event{Kind: "valid", Message: "隧道配置有效"})
			return nil
		}
		return runTunnel(ctx, c)
	case "run-managed", "validate-managed":
		m, err := readManagedInput(in)
		if err != nil {
			return err
		}
		c, err := fetchManaged(ctx, m.URL)
		if err == nil {
			c, err = c.selectEntries(m.Entries)
		}
		if err != nil {
			return err
		}
		if command == "validate-managed" {
			emit(Event{Kind: "valid", Message: "远端隧道配置有效"})
			return nil
		}
		return runTunnel(ctx, c)
	}
	return errors.New("usage: mptcp-client version | doctor | run [entry...] | validate [entry...] | run-managed | validate-managed (JSON on stdin)")
}
