package multipath

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MaxRouteName bounds the route name carried at the start of a tunnel Stream.
const MaxRouteName = 32

// MaxCustomTarget bounds a destination a client gives in place of a route name.
const MaxCustomTarget = 255

// maxCustomTargets bounds the destinations remembered for their DNS answer.
const maxCustomTargets = 256

const (
	productStatusNoUOT       byte = 1
	productStatusUnreachable byte = 3
	productStatusNoRoute     byte = 5
)

var (
	ErrRouteUnknown     = errors.New("the tunnel Landing has no such route")
	ErrRouteUnreachable = errors.New("the tunnel Landing cannot reach this route's destination")
)

// Route is one destination behind a tunnel Landing. TCP and UDP are "IP:port"
// or "domain:port", resolved by the Landing. A client selects a route by Name, or gives a
// destination of its own, which then serves both TCP and UDP.
type Route struct {
	Name string
	TCP  string
	UDP  string
}

// RouteStats counts business payload, seen from the Landing.
type RouteStats struct {
	Name       string `json:"name"`
	Address    string `json:"address,omitempty"` // in use now, after DNS
	Active     int64  `json:"active"`
	UDPActive  int64  `json:"udp_active,omitempty"`
	Opened     uint64 `json:"opened"`
	Failed     uint64 `json:"failed"`
	Uploaded   uint64 `json:"uploaded"`
	Downloaded uint64 `json:"downloaded"`
}

type routeCounters struct {
	active, udpActive        atomic.Int64
	opened, failed, up, down atomic.Uint64
}

type serverRoute struct {
	*routeCounters
	config   Route
	tcp, udp *target
}

// customTargets serves the destinations given by clients. They share one set of
// counters, because their number is not bounded by any configuration.
type customTargets struct {
	counters routeCounters
	mu       sync.Mutex
	known    map[string]*serverRoute
}

// ValidCustomTarget accepts what OpenRoute may use in place of a route name.
func ValidCustomTarget(address string) error {
	if len(address) > MaxCustomTarget {
		return errors.New("the destination is too long")
	}
	return ValidDestination(address)
}

func (c *customTargets) route(ctx context.Context, address string) *serverRoute {
	if ValidCustomTarget(address) != nil {
		return nil
	}
	c.mu.Lock()
	r := c.known[address]
	if r == nil {
		t, err := newTarget(address)
		if err != nil {
			c.mu.Unlock()
			return nil
		}
		if c.known == nil || len(c.known) >= maxCustomTargets {
			c.known = map[string]*serverRoute{}
		}
		r = &serverRoute{routeCounters: &c.counters, config: Route{TCP: address, UDP: address}, tcp: t, udp: t}
		c.known[address] = r
		c.mu.Unlock()
		return r
	}
	c.mu.Unlock()
	// Follow DNS changes while the destination is in use; the last answer
	// serves this connection.
	go r.tcp.refresh(ctx, targetRefreshEvery)
	return r
}

// CustomSnapshot counts everything sent to destinations given by clients.
func (srv *Server) CustomSnapshot() RouteStats {
	return srv.custom.counters.snapshot("")
}

func (c *routeCounters) snapshot(name string) RouteStats {
	return RouteStats{Name: name, Active: c.active.Load(), UDPActive: c.udpActive.Load(), Opened: c.opened.Load(), Failed: c.failed.Load(), Uploaded: c.up.Load(), Downloaded: c.down.Load()}
}

func ValidRouteName(name string) bool {
	if name == "" || len(name) > MaxRouteName {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// NewTunnelServer accepts only tunnel sessions and forwards each Stream to the
// route it names. All routes share the Session's Carriers and scheduler.
func NewTunnelServer(ctx context.Context, token string, routes []Route, maxSessions int, requested SchedulerMode) (*Server, error) {
	// The placeholder backend is never used: only named routes are served.
	srv, err := newServer(ctx, token, "127.0.0.1:0", maxSessions, requested)
	if err != nil {
		return nil, err
	}
	srv.tunnel = true
	if err = srv.SetRoutes(routes); err != nil {
		srv.Close()
		return nil, err
	}
	go srv.refreshTargets()
	return srv, nil
}

// SetRoutes replaces the route table. Open connections are not touched; new
// ones use the new table at once.
func (srv *Server) SetRoutes(routes []Route) error {
	if !srv.tunnel {
		return errors.New("only a tunnel Landing has routes")
	}
	srv.routeUpdate.Lock()
	defer srv.routeUpdate.Unlock()
	var old map[string]*serverRoute
	if p := srv.routes.Load(); p != nil {
		old = *p
	}
	table := make(map[string]*serverRoute, len(routes))
	for _, r := range routes {
		if !ValidRouteName(r.Name) || table[r.Name] != nil {
			return fmt.Errorf("route name %q is invalid or repeated", r.Name)
		}
		if r.TCP == "" && r.UDP == "" {
			return fmt.Errorf("route %s has no destination", r.Name)
		}
		before := old[r.Name]
		if before != nil && before.config == r {
			table[r.Name] = before
			continue
		}
		out := &serverRoute{config: r, routeCounters: &routeCounters{}}
		if before != nil {
			out.routeCounters = before.routeCounters
		}
		var err error
		if r.TCP != "" {
			if out.tcp, err = newTarget(r.TCP); err != nil {
				return fmt.Errorf("route %s: %w", r.Name, err)
			}
		}
		if r.UDP != "" {
			if out.udp, err = newTarget(r.UDP); err != nil {
				return fmt.Errorf("route %s: %w", r.Name, err)
			}
		}
		table[r.Name] = out
	}
	srv.routes.Store(&table)
	for name, r := range table {
		if r != old[name] {
			go r.refresh(srv.ctx, targetRetryLookup)
		}
	}
	return nil
}

func (r *serverRoute) refresh(ctx context.Context, age time.Duration) {
	for _, t := range []*target{r.tcp, r.udp} {
		if t != nil {
			_ = t.refresh(ctx, age)
		}
	}
}

func (srv *Server) refreshTargets() {
	ticker := time.NewTicker(targetRefreshEvery)
	defer ticker.Stop()
	for {
		select {
		case <-srv.ctx.Done():
			return
		case <-ticker.C:
			for _, r := range *srv.routes.Load() {
				go r.refresh(srv.ctx, targetRetryLookup)
			}
		}
	}
}

func (srv *Server) route(name string) *serverRoute {
	if srv.tunnel {
		if strings.Contains(name, ":") { // never part of a route name
			return srv.custom.route(srv.ctx, name)
		}
		return (*srv.routes.Load())[name]
	}
	if name != "" {
		return nil
	}
	return &srv.single
}

func (srv *Server) RouteSnapshots() []RouteStats {
	out := []RouteStats{}
	if p := srv.routes.Load(); p != nil {
		for name, r := range *p {
			s := r.snapshot(name)
			if r.tcp != nil {
				if a := r.tcp.known(); len(a) > 0 {
					s.Address = a[0]
				}
			}
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// DialTunnel opens one Session shared by every route.
func DialTunnel(ctx context.Context, addresses []string, token string, mode SchedulerMode, capacities []PathCapacity) (*Session, error) {
	return dialClientPolicy(ctx, addresses, token, mode, capacities, true)
}

// OpenRoute opens a TCP Stream to the named route, or to a custom target. It does not wait for the
// Landing to reach the destination; a failure surfaces on the first Read.
func (s *Session) OpenRoute(ctx context.Context, route string) (*Stream, error) {
	return s.openProductService(ctx, productServiceTCP, route)
}

// RouteError reports why the Landing refused this Stream, or nil.
func (st *Stream) RouteError() error {
	st.readMu.Lock()
	defer st.readMu.Unlock()
	if errors.Is(st.productReplyErr, ErrRouteUnknown) || errors.Is(st.productReplyErr, ErrRouteUnreachable) {
		return st.productReplyErr
	}
	return nil
}

// Usable reports whether the Session has at least one working Carrier.
func (s *Session) Usable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	for _, c := range s.paths {
		if c.active {
			return true
		}
	}
	return false
}
