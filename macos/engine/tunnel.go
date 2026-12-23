package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"mptcp-desktop/engine/multipath"
)

// EntryStatus is one local entry as shown by the desktop clients. Byte counts
// are application payload in both directions, TCP and UDP together.
type EntryStatus struct {
	Route       string `json:"route"`
	Name        string `json:"name"`
	ListenPort  int    `json:"listen_port"`
	Connections int64  `json:"connections"`
	UDPFlows    int64  `json:"udp_flows,omitempty"`
	Sent        uint64 `json:"sent"`
	Received    uint64 `json:"received"`
	Opened      uint64 `json:"opened"`
	Failed      uint64 `json:"failed,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

type tunnelEntry struct {
	Entry
	listener                       net.Listener
	active                         atomic.Int64
	sent, received, opened, failed atomic.Uint64
	mu                             sync.Mutex
	lastError                      string
	udp                            *multipath.UOTClient
	udpSent, udpReceived           uint64 // from earlier Sessions
}

func (e *tunnelEntry) fail(err error) {
	e.failed.Add(1)
	e.mu.Lock()
	e.lastError = err.Error()
	e.mu.Unlock()
}

func (e *tunnelEntry) status() EntryStatus {
	out := EntryStatus{Route: e.Route, Name: e.label(), ListenPort: e.ListenPort, Connections: e.active.Load(), Sent: e.sent.Load(), Received: e.received.Load(), Opened: e.opened.Load(), Failed: e.failed.Load()}
	e.mu.Lock()
	defer e.mu.Unlock()
	out.LastError = e.lastError
	out.Sent += e.udpSent
	out.Received += e.udpReceived
	if e.udp != nil {
		u := e.udp.Snapshot()
		out.UDPFlows = int64(u.Connections)
		out.Sent += u.Sent
		out.Received += u.Received
	}
	return out
}

// tunnel owns the local ports for its whole life and replaces the Session
// behind them when the Landing restarts or every Relay is lost.
type tunnel struct {
	config  TunnelConfig
	entries []*tunnelEntry
	mu      sync.Mutex
	session *multipath.Session
	changed chan struct{}
}

// userspaceDesiredNOFILE leaves room for two sockets per local connection.
const userspaceDesiredNOFILE = 16384

const (
	// A connection made while the tunnel reconnects waits this long.
	sessionWait     = 10 * time.Second
	connectionIdle  = 15 * time.Minute
	tunnelRetryBase = 250 * time.Millisecond
	tunnelRetryMax  = 10 * time.Second
)

func (t *tunnel) setSession(s *multipath.Session) {
	t.mu.Lock()
	t.session = s
	close(t.changed)
	t.changed = make(chan struct{})
	t.mu.Unlock()
}

func (t *tunnel) current(ctx context.Context) (*multipath.Session, error) {
	ctx, cancel := context.WithTimeout(ctx, sessionWait)
	defer cancel()
	for {
		t.mu.Lock()
		s, changed := t.session, t.changed
		t.mu.Unlock()
		// With every line down the old Session may be about to end: wait
		// for it to recover or to be replaced.
		if s != nil && s.Usable() {
			return s, nil
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("隧道尚未连上")
		case <-changed:
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (t *tunnel) statuses() []EntryStatus {
	out := make([]EntryStatus, 0, len(t.entries))
	for _, e := range t.entries {
		out = append(out, e.status())
	}
	return out
}

func runTunnel(parent context.Context, c TunnelConfig) error {
	if err := ensureUserspaceFileLimit(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	t := &tunnel{config: c, changed: make(chan struct{})}
	var workers sync.WaitGroup
	defer func() {
		cancel()
		for _, e := range t.entries {
			e.listener.Close()
		}
		workers.Wait()
	}()
	for _, entry := range c.Entries {
		l, err := multipath.PlainListen(ctx, entry.address())
		if err != nil {
			return fmt.Errorf("入口 %s 的本地端口 %d 不可用: %w", entry.label(), entry.ListenPort, err)
		}
		e := &tunnelEntry{Entry: entry, listener: l}
		t.entries = append(t.entries, e)
	}
	serveErr := make(chan error, len(t.entries))
	for _, e := range t.entries {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if err := t.serve(ctx, e); err != nil {
				serveErr <- err
			}
		}()
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); t.maintain(ctx) }()
	defer func() { cancel(); <-stopped }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-serveErr:
		return err
	}
}

// maintain keeps one Session alive until ctx ends.
func (t *tunnel) maintain(ctx context.Context) {
	addresses := make([]string, len(t.config.Relays))
	for i, r := range t.config.Relays {
		addresses[i] = r.address()
	}
	mode, _ := t.config.scheduler()
	capacities, _ := t.config.capacities()
	delay, attempt := tunnelRetryBase, 0
	for ctx.Err() == nil {
		attempt++
		if attempt == 1 {
			emit(Event{Kind: "connecting", Message: "正在建立隧道", Entries: t.statuses()})
		}
		s, err := multipath.DialTunnel(ctx, addresses, t.config.TransportKey, mode, capacities)
		if err == nil {
			delay, attempt = tunnelRetryBase, 0
			t.hold(ctx, s)
			if ctx.Err() != nil {
				return
			}
			emit(Event{Kind: "reconnecting", Message: "隧道中断，正在重新连接：" + s.Err().Error(), Entries: t.statuses()})
			continue
		}
		if ctx.Err() != nil {
			return
		}
		emit(Event{Kind: "reconnecting", Message: err.Error(), RetryAttempt: attempt, RetryAfterSeconds: int((delay + time.Second - 1) / time.Second), Entries: t.statuses()})
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(tunnelRetryMax, 2*delay)
	}
}

func (t *tunnel) hold(ctx context.Context, s *multipath.Session) {
	defer s.Close()
	t.setSession(s)
	defer t.setSession(nil)
	for _, e := range t.entries {
		if !e.UDP {
			continue
		}
		u, err := multipath.StartClientUOTRoute(s, e.address(), e.Route)
		if err != nil {
			e.fail(err)
			emit(Event{Kind: "warning", Message: fmt.Sprintf("入口 %s 的 UDP 未启用：%v", e.label(), err)})
			continue
		}
		e.mu.Lock()
		e.udp = u
		e.mu.Unlock()
		defer func() {
			u.Close()
			last := u.Snapshot()
			e.mu.Lock()
			e.udp = nil
			e.udpSent += last.Sent
			e.udpReceived += last.Received
			e.mu.Unlock()
		}()
	}
	t.emitStats("listening", s)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.Done():
			return
		case <-ticker.C:
			t.emitStats("stats", s)
		}
	}
}

func (t *tunnel) emitStats(kind string, session *multipath.Session) {
	s := session.Snapshot()
	var connections int64
	for _, e := range t.entries {
		connections += e.active.Load()
	}
	emit(Event{SchedulerStats: s.SchedulerStats, Kind: kind, Entries: t.statuses(), Paths: s.Paths, Connections: connections, Sent: int64(s.Sent), Received: int64(s.Received), PathStats: s.PathStats, ReorderBytes: s.ReorderBytes, ReorderPeak: s.ReorderPeak, PendingBytes: s.PendingBytes, Retransmits: s.Retransmits, WindowWaits: s.WindowWaits, ReceiveCredit: s.ReceiveCredit, ReceiveAllocated: s.ReceiveAllocated, WindowTarget: s.WindowTarget, StreamAllowance: s.StreamAllowance, SessionRefillTarget: s.SessionRefillTarget, ReceivePressure: s.ReceivePressure, CreditRTTMS: s.CreditRTTMS, CreditBaseRTTMS: s.CreditBaseRTTMS, DemandStreams: s.DemandStreams, BulkStreams: s.BulkStreams, ReadyFrames: s.ReadyFrames, Resources: &s.Resources, Lifecycle: &s.Lifecycle, Version: multipath.Version, SourceID: multipath.SourceID, WireProtocol: multipath.WireProtocol})
}

type countedLocal struct {
	multipath.HalfConn
	e *tunnelEntry
}

func (c countedLocal) Read(p []byte) (int, error) {
	n, err := c.HalfConn.Read(p)
	c.e.sent.Add(uint64(n))
	return n, err
}

func (c countedLocal) Write(p []byte) (int, error) {
	n, err := c.HalfConn.Write(p)
	c.e.received.Add(uint64(n))
	return n, err
}

func (t *tunnel) serve(ctx context.Context, e *tunnelEntry) error {
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, multipath.MaxStreams)
	for {
		conn, err := e.listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if !multipath.TemporaryAcceptError(err) {
				return fmt.Errorf("入口 %s: %w", e.label(), err)
			}
			e.fail(err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			e.fail(errors.New("本地连接过多"))
			conn.Close()
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-slots }()
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			local, ok := conn.(multipath.HalfConn)
			if !ok {
				return
			}
			e.active.Add(1)
			defer e.active.Add(-1)
			session, err := t.current(ctx)
			if err == nil {
				session.NoteLocalConnection(1)
				defer session.NoteLocalConnection(-1)
				var stream *multipath.Stream
				if stream, err = session.OpenRoute(ctx, e.Route); err == nil {
					e.opened.Add(1)
					multipath.Bridge(ctx, countedLocal{local, e}, stream, connectionIdle)
					err = stream.RouteError()
				}
			}
			if err != nil && ctx.Err() == nil {
				e.fail(err)
			}
		}()
	}
}
