package multipath

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	targetRefreshEvery = 30 * time.Second
	targetLookupLimit  = 3 * time.Second
	targetRetryLookup  = time.Second
	targetDialLimit    = 5 * time.Second
)

var domainPattern = regexp.MustCompile(`^([A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z][A-Za-z0-9-]{0,61}[A-Za-z0-9]\.?$`)

var lookupTarget = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func usableTarget(a netip.Addr) bool {
	return a.IsValid() && !a.IsUnspecified() && !a.IsMulticast()
}

// ValidDestination accepts "IP:port" and "domain:port".
func ValidDestination(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("invalid port in %q", address)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !usableTarget(ip) {
			return fmt.Errorf("%q is not a unicast address", address)
		}
		return nil
	}
	if host != "localhost" && (len(host) > 253 || !domainPattern.MatchString(host)) {
		return fmt.Errorf("%q needs an IP address or a domain name", address)
	}
	return nil
}

// target is one destination. A domain is resolved ahead of use and again in the
// background, so a connection never waits for DNS once an answer is known, and
// a failing resolver leaves the last good answer in place.
type target struct {
	host, port string // host is empty for a fixed address
	lookup     sync.Mutex
	mu         sync.Mutex
	addrs      []string
	tried      time.Time
}

func newTarget(address string) (*target, error) {
	if err := ValidDestination(address); err != nil {
		return nil, err
	}
	host, port, _ := net.SplitHostPort(address)
	if _, err := netip.ParseAddr(host); err == nil {
		return &target{addrs: []string{address}}, nil
	}
	return &target{host: host, port: port}, nil
}

func (t *target) known() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.addrs
}

// refresh asks the resolver unless it was asked within the last age.
func (t *target) refresh(ctx context.Context, age time.Duration) error {
	if t.host == "" {
		return nil
	}
	t.lookup.Lock()
	defer t.lookup.Unlock()
	t.mu.Lock()
	recent := !t.tried.IsZero() && time.Since(t.tried) < age
	t.mu.Unlock()
	if recent {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, targetLookupLimit)
	defer cancel()
	found, err := lookupTarget(ctx, t.host)
	var v4, v6 []string
	for _, a := range found {
		if a = a.Unmap(); !usableTarget(a) {
			continue
		}
		if s := net.JoinHostPort(a.String(), t.port); a.Is4() {
			v4 = append(v4, s)
		} else {
			v6 = append(v6, s)
		}
	}
	addrs := append(v4, v6...)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tried = time.Now()
	if len(addrs) == 0 {
		if err == nil {
			err = errors.New("no usable address")
		}
		return fmt.Errorf("resolve %s: %w", t.host, err)
	}
	// Keep the address in use first while the answer still contains it.
	if len(t.addrs) > 0 {
		if i := slices.Index(addrs, t.addrs[0]); i > 0 {
			addrs[0], addrs[i] = addrs[i], addrs[0]
		}
	}
	t.addrs = addrs
	return nil
}

func (t *target) resolve(ctx context.Context) ([]string, error) {
	if a := t.known(); len(a) > 0 {
		return a, nil
	}
	err := t.refresh(ctx, targetRetryLookup)
	if a := t.known(); len(a) > 0 {
		return a, nil
	}
	if err == nil {
		err = fmt.Errorf("resolve %s: no answer", t.host)
	}
	return nil, err
}

func (t *target) dial(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, targetDialLimit)
	defer cancel()
	addrs, err := t.resolve(ctx)
	if err != nil {
		return nil, err
	}
	c, err := t.dialAny(ctx, addrs)
	if err != nil && t.host != "" && ctx.Err() == nil {
		// The destination may just have moved.
		_ = t.refresh(ctx, targetRetryLookup)
		if again := t.known(); !slices.Equal(again, addrs) {
			return t.dialAny(ctx, again)
		}
	}
	return c, err
}

func (t *target) dialAny(ctx context.Context, addrs []string) (net.Conn, error) {
	var last error
	for i, a := range addrs {
		each, cancel := context.WithTimeout(ctx, targetDialLimit)
		if rest := len(addrs) - i; rest > 1 {
			cancel()
			each, cancel = context.WithTimeout(ctx, targetDialLimit/3)
		}
		c, err := PlainDial(each, a)
		cancel()
		if err == nil {
			useBBR(c)
			if i > 0 {
				t.prefer(a)
			}
			return c, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

func (t *target) prefer(address string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := slices.Index(t.addrs, address); i > 0 {
		next := slices.Clone(t.addrs)
		next[0], next[i] = next[i], next[0]
		t.addrs = next
	}
}

func (t *target) dialUDP(ctx context.Context) (*net.UDPConn, error) {
	addrs, err := t.resolve(ctx)
	if err != nil {
		return nil, err
	}
	a, err := net.ResolveUDPAddr("udp", addrs[0])
	if err != nil {
		return nil, err
	}
	return net.DialUDP("udp", nil, a)
}
