package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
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
	ctx                            context.Context
	cancel                         context.CancelFunc
	done                           chan struct{} // the entry has released its port
	active                         atomic.Int64
	sent, received, opened, failed atomic.Uint64
	mu                             sync.Mutex
	name                           string // the only part that may change in place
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

// label is the display name; Entry.Name is what the entry was created with.
func (e *tunnelEntry) label() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.name
}

func (e *tunnelEntry) rename(name string) {
	e.mu.Lock()
	e.name = name
	e.mu.Unlock()
}

func (e *tunnelEntry) status() EntryStatus {
	out := EntryStatus{Route: e.Route, ListenPort: e.ListenPort, Connections: e.active.Load(), Sent: e.sent.Load(), Received: e.received.Load(), Opened: e.opened.Load(), Failed: e.failed.Load()}
	e.mu.Lock()
	defer e.mu.Unlock()
	out.LastError = e.lastError
	out.Name = e.name
	out.Sent += e.udpSent
	out.Received += e.udpReceived
	if e.udp != nil {
		u := e.udp.Snapshot()
		out.UDPFlows = int64(u.Connections)
		out.Sent += u.SentBytes
		out.Received += u.ReceivedBytes
	}
	return out
}

// tunnel owns the local ports and replaces the Session behind them when the
// Landing restarts, every Relay is lost, or the tunnel part is reconfigured.
type tunnel struct {
	mu      sync.Mutex
	config  TunnelConfig
	entries []*tunnelEntry
	blocked []Entry // local landings whose port a remote one uses
	session *multipath.Session
	changed chan struct{} // closed when the Session changes
	redial  context.CancelFunc
}

// userspaceDesiredNOFILE leaves room for two sockets per local connection.
const userspaceDesiredNOFILE = 16384

const (
	// A connection made while the tunnel reconnects waits this long.
	sessionWait     = 10 * time.Second
	connectionIdle  = 15 * time.Minute
	tunnelRetryBase = 250 * time.Millisecond
	tunnelRetryMax  = 10 * time.Second

	// A home uplink is shared by all lines and is often policed. Staying below
	// it keeps every line moving; downloads are not affected.
	uploadLimitMbps = 50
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

func (t *tunnel) list() []*tunnelEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.entries
}

func (t *tunnel) statuses() []EntryStatus {
	out := []EntryStatus{}
	for _, e := range t.list() {
		out = append(out, e.status())
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, e := range t.blocked {
		out = append(out, EntryStatus{Route: e.Route, Name: e.label(), ListenPort: e.ListenPort, LastError: "端口冲突"})
	}
	return out
}

func runTunnel(parent context.Context, c TunnelConfig, updates <-chan TunnelConfig) error {
	if err := ensureUserspaceFileLimit(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	t := &tunnel{config: c, changed: make(chan struct{})}
	t.setEntries(ctx, c)
	stopped := make(chan struct{})
	go func() { defer close(stopped); t.maintain(ctx) }()
	defer func() {
		cancel()
		<-stopped
		t.setEntries(ctx, TunnelConfig{})
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case c := <-updates:
			t.apply(ctx, c)
		}
	}
}

func (t *tunnel) apply(ctx context.Context, c TunnelConfig) {
	t.mu.Lock()
	same := t.config.Tunnel.same(c.Tunnel)
	t.config = c
	redial := t.redial
	t.mu.Unlock()
	t.setEntries(ctx, c)
	message := "落地已更新，隧道未中断"
	if !same {
		message = "隧道信息已更新，正在重新连接"
		if redial != nil {
			redial()
		}
	}
	emit(Event{Kind: "config_applied", Message: message, Entries: t.statuses()})
}

// setEntries opens, closes and keeps local ports so that they match want. An
// entry whose target and port are unchanged keeps its connections and counters.
func (t *tunnel) setEntries(ctx context.Context, c TunnelConfig) {
	want, blocked := c.entries()
	old := t.list()
	next := make([]*tunnelEntry, len(want))
	for i, w := range want {
		for _, e := range old {
			if e.Route == w.Route && e.Address == w.Address && e.ListenPort == w.ListenPort {
				e.rename(w.label())
				next[i] = e
			}
		}
	}
	for _, e := range old {
		if !slices.Contains(next, e) {
			e.cancel()
			<-e.done // the port may be reused right away
		}
	}
	for i, w := range want {
		if next[i] == nil {
			e := &tunnelEntry{Entry: w, name: w.label(), done: make(chan struct{})}
			e.ctx, e.cancel = context.WithCancel(ctx)
			next[i] = e
			go func() { defer close(e.done); t.serve(e) }()
		}
	}
	t.mu.Lock()
	before := t.blocked
	t.entries, t.blocked = next, blocked
	t.mu.Unlock()
	for _, e := range blocked {
		if !slices.Contains(before, e) {
			emit(Event{Kind: "warning", Message: fmt.Sprintf("本地落地 %s 的端口 %d 已被远端落地使用，暂不打开", e.label(), e.ListenPort)})
		}
	}
}

// maintain keeps one Session alive until ctx ends.
func (t *tunnel) maintain(ctx context.Context) {
	delay, attempt := tunnelRetryBase, 0
	for ctx.Err() == nil {
		attempt++
		if attempt == 1 {
			emit(Event{Kind: "connecting", Message: "正在建立隧道", Entries: t.statuses()})
		}
		round, stop := context.WithCancel(ctx)
		t.mu.Lock()
		c := t.config.Tunnel
		t.redial = stop
		t.mu.Unlock()
		addresses := make([]string, len(c.Relays))
		for i, r := range c.Relays {
			addresses[i] = r.address()
		}
		mode, _ := c.scheduler()
		capacities, _ := c.capacities()
		s, err := multipath.DialTunnel(round, addresses, c.TransportKey, mode, capacities)
		if err == nil {
			s.LimitUpload(uploadLimitMbps)
			t.hold(round, s)
			err = s.Err()
		}
		replaced := round.Err() != nil
		stop()
		if ctx.Err() != nil {
			return
		}
		if s != nil || replaced {
			delay, attempt = tunnelRetryBase, 0
			if !replaced {
				emit(Event{Kind: "reconnecting", Message: "隧道中断，正在重新连接：" + err.Error(), Entries: t.statuses()})
			}
			continue
		}
		emit(Event{Kind: "reconnecting", Message: err.Error(), RetryAttempt: attempt, RetryAfterSeconds: int((delay + time.Second - 1) / time.Second), Entries: t.statuses()})
		select {
		case <-round.Done():
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(tunnelRetryMax, 2*delay)
	}
}

// udpRetryTicks spaces attempts for an entry whose UDP is not available yet,
// for example because the Landing has not fetched a new route.
const udpRetryTicks = 5

func (t *tunnel) hold(ctx context.Context, s *multipath.Session) {
	defer s.Close()
	t.setSession(s)
	defer t.setSession(nil)
	var udp sync.WaitGroup
	defer udp.Wait()
	started := map[*tunnelEntry]bool{}
	startUDP := func() {
		for _, e := range t.list() {
			if !started[e] && e.ctx.Err() == nil {
				started[e] = true
				udp.Add(1)
				go func() { defer udp.Done(); e.serveUDP(ctx, s) }()
			}
		}
	}
	startUDP()
	t.emitStats("listening", s)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.Close()
			return
		case <-s.Done():
			return
		case <-ticker.C:
			startUDP()
			t.emitStats("stats", s)
		}
	}
}

// serveUDP runs the UDP side of one entry on one Session.
func (e *tunnelEntry) serveUDP(ctx context.Context, s *multipath.Session) {
	warned := false
	for {
		u, err := multipath.StartClientUOTRoute(s, e.address(), e.target())
		if err == nil {
			e.mu.Lock()
			e.udp = u
			e.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-s.Done():
			case <-e.ctx.Done():
			}
			u.Close()
			last := u.Snapshot()
			e.mu.Lock()
			e.udp = nil
			e.udpSent += last.SentBytes
			e.udpReceived += last.ReceivedBytes
			e.mu.Unlock()
			return
		}
		if !warned && s.Err() == nil && ctx.Err() == nil {
			warned = true
			e.fail(fmt.Errorf("UDP 未启用：%w", err))
			emit(Event{Kind: "warning", Message: fmt.Sprintf("入口 %s 的 UDP 未启用，会自动重试：%v", e.label(), err)})
		}
		select {
		case <-ctx.Done():
			return
		case <-s.Done():
			return
		case <-e.ctx.Done():
			return
		case <-time.After(udpRetryTicks * time.Second):
		}
	}
}

func (t *tunnel) emitStats(kind string, session *multipath.Session) {
	s := session.Snapshot()
	var connections int64
	for _, e := range t.list() {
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

// serve owns the TCP port of one entry until the entry is cancelled. A port in
// use by another program is reported and retried; other entries keep working.
func (t *tunnel) serve(e *tunnelEntry) {
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, multipath.MaxStreams)
	for reported := false; e.ctx.Err() == nil; {
		l, err := multipath.PlainListen(e.ctx, e.address())
		if err == nil {
			reported = false
			stop := context.AfterFunc(e.ctx, func() { l.Close() })
			err = t.accept(e, l, slots, &workers)
			stop()
			l.Close()
		}
		if e.ctx.Err() != nil {
			return
		}
		if !reported {
			reported = true
			e.fail(fmt.Errorf("本地端口 %d 不可用：%w", e.ListenPort, err))
			emit(Event{Kind: "warning", Message: fmt.Sprintf("入口 %s 的本地端口 %d 不可用，会自动重试：%v", e.label(), e.ListenPort, err)})
		}
		select {
		case <-e.ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

func (t *tunnel) accept(e *tunnelEntry, l net.Listener, slots chan struct{}, workers *sync.WaitGroup) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			if e.ctx.Err() != nil || !multipath.TemporaryAcceptError(err) {
				return err
			}
			e.fail(err)
			select {
			case <-e.ctx.Done():
				return err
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
			t.forward(e, conn)
		}()
	}
}

func (t *tunnel) forward(e *tunnelEntry, conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(e.ctx, func() { conn.Close() })
	defer stop()
	local, ok := conn.(multipath.HalfConn)
	if !ok {
		return
	}
	e.active.Add(1)
	defer e.active.Add(-1)
	session, err := t.current(e.ctx)
	if err == nil {
		session.NoteLocalConnection(1)
		defer session.NoteLocalConnection(-1)
		var stream *multipath.Stream
		if stream, err = session.OpenRoute(e.ctx, e.target()); err == nil {
			e.opened.Add(1)
			multipath.Bridge(e.ctx, countedLocal{local, e}, stream, connectionIdle)
			err = stream.RouteError()
		}
	}
	if err != nil && e.ctx.Err() == nil {
		e.fail(routeMessage(err))
	}
}

func routeMessage(err error) error {
	switch {
	case errors.Is(err, multipath.ErrRouteUnknown):
		return errors.New("隧道出口还没有这个落地")
	case errors.Is(err, multipath.ErrRouteUnreachable):
		return errors.New("隧道出口连不上这个落地")
	}
	return err
}
