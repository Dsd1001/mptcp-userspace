package multipath

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"sync/atomic"
)

// MaxRouteName bounds the route name carried at the start of a tunnel Stream.
const MaxRouteName = 32

const (
	productStatusNoUOT       byte = 1
	productStatusUnreachable byte = 3
	productStatusNoRoute     byte = 5
)

var (
	ErrRouteUnknown     = errors.New("the tunnel Landing has no such route")
	ErrRouteUnreachable = errors.New("the tunnel Landing cannot reach this route's destination")
)

// Route is one destination behind a tunnel Landing. TCP and UDP are fixed
// addresses; a client selects a route by Name and can never supply an address.
type Route struct {
	Name string
	TCP  string
	UDP  string
}

// RouteStats counts business payload, seen from the Landing.
type RouteStats struct {
	Name       string `json:"name"`
	Active     int64  `json:"active"`
	UDPActive  int64  `json:"udp_active,omitempty"`
	Opened     uint64 `json:"opened"`
	Failed     uint64 `json:"failed"`
	Uploaded   uint64 `json:"uploaded"`
	Downloaded uint64 `json:"downloaded"`
}

type serverRoute struct {
	tcp                      string
	udp                      *net.UDPAddr
	active, udpActive        atomic.Int64
	opened, failed, up, down atomic.Uint64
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
	if len(routes) == 0 {
		return nil, errors.New("a tunnel Landing requires at least one route")
	}
	table := make(map[string]*serverRoute, len(routes))
	for _, r := range routes {
		if !ValidRouteName(r.Name) || table[r.Name] != nil {
			return nil, fmt.Errorf("route name %q is invalid or repeated", r.Name)
		}
		if r.TCP == "" && r.UDP == "" {
			return nil, fmt.Errorf("route %s has no destination", r.Name)
		}
		out := &serverRoute{tcp: r.TCP}
		if r.TCP != "" {
			if _, _, err := net.SplitHostPort(r.TCP); err != nil {
				return nil, fmt.Errorf("route %s: %w", r.Name, err)
			}
		}
		if r.UDP != "" {
			a, err := resolveUOTBackend(r.UDP)
			if err != nil {
				return nil, fmt.Errorf("route %s: %w", r.Name, err)
			}
			out.udp = a
		}
		table[r.Name] = out
	}
	// The placeholder backend is unreachable: with a route table, only named
	// routes are served.
	srv, err := newServer(ctx, token, "127.0.0.1:0", maxSessions, requested)
	if err != nil {
		return nil, err
	}
	srv.routes = table
	return srv, nil
}

func (srv *Server) route(name string) *serverRoute {
	if srv.routes != nil {
		return srv.routes[name]
	}
	if name != "" {
		return nil
	}
	return &srv.single
}

func (srv *Server) RouteSnapshots() []RouteStats {
	out := make([]RouteStats, 0, len(srv.routes))
	for name, r := range srv.routes {
		out = append(out, RouteStats{Name: name, Active: r.active.Load(), UDPActive: r.udpActive.Load(), Opened: r.opened.Load(), Failed: r.failed.Load(), Uploaded: r.up.Load(), Downloaded: r.down.Load()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// DialTunnel opens one Session shared by every route.
func DialTunnel(ctx context.Context, addresses []string, token string, mode SchedulerMode, capacities []PathCapacity) (*Session, error) {
	return dialClientPolicy(ctx, addresses, token, mode, capacities, true)
}

// OpenRoute opens a TCP Stream to the named route. It does not wait for the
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
