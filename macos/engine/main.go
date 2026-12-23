package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"reflect"
	"sync"
	"time"

	"mptcp-desktop/engine/multipath"
	"mptcp-desktop/engine/provision"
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

// ManagedInput names the two Provisioning URLs. Local adds landings of this
// device; Entries optionally limits which synced landings are opened.
type ManagedInput struct {
	TunnelURL  string   `json:"tunnel_url"`
	LandingURL string   `json:"landing_url"`
	Local      []Entry  `json:"local,omitempty"`
	Entries    []string `json:"entries,omitempty"`
}

func readManagedInput(data []byte) (ManagedInput, error) {
	var in ManagedInput
	if err := multipath.DecodeStrictJSON(data, &in); err != nil {
		return in, err
	}
	if _, err := provision.ValidateURL(in.TunnelURL); err != nil {
		return in, fmt.Errorf("tunnel_url：%w", err)
	}
	if _, err := provision.ValidateURL(in.LandingURL); err != nil {
		return in, fmt.Errorf("landing_url：%w", err)
	}
	for i, e := range in.Local {
		if e.Route == "" { // the name in status events
			in.Local[i].Route = fmt.Sprintf("local-%d", e.ListenPort)
		}
	}
	return in, nil
}

func fetchManaged(ctx context.Context, m ManagedInput) (TunnelConfig, error) {
	data, err := provision.FetchTunnel(ctx, m.TunnelURL, m.LandingURL)
	if err != nil {
		return TunnelConfig{}, err
	}
	c, err := readTunnel(data)
	if err != nil {
		return c, err
	}
	if c, err = c.selectEntries(m.Entries); err != nil {
		return c, err
	}
	c.Local = m.Local
	return c, c.validate()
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
	}
	d := json.NewDecoder(in)
	next := func() (json.RawMessage, error) {
		var raw json.RawMessage
		err := d.Decode(&raw)
		return raw, err
	}
	read := func() (TunnelConfig, error) {
		raw, err := next()
		if err != nil {
			return TunnelConfig{}, err
		}
		c, err := readTunnel(raw)
		if err != nil {
			return c, err
		}
		return c.selectEntries(args)
	}
	switch command {
	case "validate":
		if _, err := read(); err != nil {
			return err
		}
		emit(Event{Kind: "valid", Message: "隧道配置有效"})
		return nil
	case "run":
		c, err := read()
		if err != nil {
			return err
		}
		updates := make(chan TunnelConfig)
		// Every further document on standard input replaces the configuration.
		go func() {
			for {
				c, err := read()
				if err == nil {
					updates <- c
					continue
				}
				if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
					return
				}
				emit(Event{Kind: "config_rejected", Message: err.Error()})
				var syntax *json.SyntaxError
				if errors.As(err, &syntax) || errors.Is(err, io.ErrUnexpectedEOF) {
					return // the stream can no longer be followed
				}
			}
		}()
		return runTunnel(ctx, c, updates)
	case "run-managed", "validate-managed":
		raw, err := next()
		if err != nil {
			return err
		}
		m, err := readManagedInput(raw)
		if err != nil {
			return err
		}
		if command == "run-managed" {
			return runManaged(ctx, m)
		}
		if _, err = fetchManaged(ctx, m); err != nil {
			return err
		}
		emit(Event{Kind: "valid", Message: "远端隧道配置有效"})
		return nil
	}
	return errors.New("usage: mptcp-client version | doctor | run [entry...] | validate [entry...] | run-managed | validate-managed (JSON on stdin)")
}

const managedEvery = time.Minute

// runManaged keeps following the Provisioning server. A failed check leaves
// the running configuration as it is.
func runManaged(ctx context.Context, m ManagedInput) error {
	var c TunnelConfig
	for delay := time.Second; ; delay = min(30*time.Second, 2*delay) {
		var err error
		if c, err = fetchManaged(ctx, m); err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil
		}
		emit(Event{Kind: "reconnecting", Message: err.Error(), RetryAfterSeconds: int(delay / time.Second)})
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
	updates := make(chan TunnelConfig)
	go func() {
		ticker := time.NewTicker(managedEvery)
		defer ticker.Stop()
		last := c
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			next, err := fetchManaged(ctx, m)
			if err != nil {
				if ctx.Err() == nil {
					emit(Event{Kind: "warning", Message: "检查配置更新失败：" + err.Error()})
				}
				continue
			}
			if reflect.DeepEqual(next, last) {
				continue
			}
			last = next
			select {
			case <-ctx.Done():
			case updates <- next:
			}
		}
	}()
	return runTunnel(ctx, c, updates)
}
