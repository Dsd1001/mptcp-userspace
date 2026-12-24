package multipath

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Opt-in comparison of three direct Sessions with one shared tunnel. TB_BACK
// lists the real destinations; see docs/userspace/TUNNEL-2.0.0 for the setup.
type tbRelay struct {
	l     net.Listener
	rate  atomic.Int64
	hole  atomic.Bool
	late  atomic.Int64
	stuck atomic.Int64 // no delivery to the client before this time
	mu    sync.Mutex
	next  [2]time.Time
}

// tbUplink is one limit for the upload of all lines together (TB_UPLINK, in
// Mbps), like the uplink of a home connection.
var tbUplink struct {
	mu   sync.Mutex
	next time.Time
}

func tbUplinkWait(n int) {
	mbps, _ := strconv.Atoi(os.Getenv("TB_UPLINK"))
	if mbps <= 0 {
		return
	}
	u := &tbUplink
	u.mu.Lock()
	if now := time.Now(); now.Sub(u.next) > 5*time.Millisecond {
		u.next = now
	}
	u.next = u.next.Add(time.Duration(float64(n) * 8000 / float64(mbps)))
	next := u.next
	u.mu.Unlock()
	time.Sleep(time.Until(next))
}

func (r *tbRelay) pipe(dst, src net.Conn, delay time.Duration, dir int) {
	type chunk struct {
		b  []byte
		at time.Time
	}
	q := make(chan chunk, 256)
	go func() {
		defer close(q)
		for {
			b := make([]byte, 32768)
			n, err := src.Read(b)
			if n > 0 {
				q <- chunk{b[:n], time.Now().Add(delay + time.Duration(r.late.Load()))}
			}
			if err != nil {
				return
			}
		}
	}()
	broken := false
	jitter, _ := time.ParseDuration(os.Getenv("TB_JITTER"))
	var hold time.Time
	for c := range q {
		if broken {
			continue
		}
		// Jitter: the whole line pauses for a random time about 20 times/s.
		if now := time.Now(); jitter > 0 && now.After(hold) {
			hold = now.Add(50 * time.Millisecond)
			time.Sleep(time.Duration(rand.Int63n(int64(jitter))))
		}
		time.Sleep(time.Until(c.at))
		r.mu.Lock()
		if now := time.Now(); now.Sub(r.next[dir]) > 5*time.Millisecond {
			r.next[dir] = now
		}
		r.next[dir] = r.next[dir].Add(time.Duration(float64(time.Second) * float64(len(c.b)) / float64(r.rate.Load())))
		next := r.next[dir]
		r.mu.Unlock()
		time.Sleep(time.Until(next))
		if dir == 1 {
			tbUplinkWait(len(c.b))
		} else {
			for d := time.Until(time.Unix(0, r.stuck.Load())); d > 0; d = time.Until(time.Unix(0, r.stuck.Load())) {
				time.Sleep(d)
			}
		}
		for r.hole.Load() {
			time.Sleep(20 * time.Millisecond)
		}
		if writeAll(dst, c.b) != nil {
			broken = true
			src.Close()
		}
	}
	dst.Close()
}

// tbRelays forwards 8 rate-limited lines. Like a real Relay, every Landing
// behind one line shares that line's capacity.
func tbRelays(t *testing.T, ctx context.Context, landings []string) (relays []*tbRelay, addrs [][]string) {
	addrs = make([][]string, len(landings))
	for i := 0; i < 8; i++ {
		r := &tbRelay{}
		r.rate.Store(94e6 / 8)
		if v, _ := strconv.Atoi(os.Getenv("TB_RATE")); v > 0 { // real line, still configured as 94
			r.rate.Store(int64(v) * 1e6 / 8)
		}
		relays = append(relays, r)
		delay := time.Duration(8+i) * time.Millisecond
		for k, target := range landings {
			l, err := PlainListen(ctx, "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addrs[k] = append(addrs[k], l.Addr().String())
			d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, byte(10+i))}}
			go func() {
				for {
					a, err := l.Accept()
					if err != nil {
						return
					}
					b, err := d.DialContext(ctx, "tcp", target)
					if err != nil {
						a.Close()
						continue
					}
					go r.pipe(a, b, delay, 0)
					go r.pipe(b, a, delay, 1)
				}
			}()
		}
	}
	return
}

func TestTunnelComparison(t *testing.T) {
	back := strings.Split(os.Getenv("TB_BACK"), ",")
	if back[0] == "" {
		t.Skip("set TB_BACK to run")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 58*time.Second)
	defer cancel()
	caps := make([]PathCapacity, 8)
	for i := range caps {
		caps[i] = PathCapacity{DownloadMbps: 94, UploadMbps: 94}
	}
	var servers []*Server
	serve := func(srv *Server, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		servers = append(servers, srv)
		l, err := PlainListen(ctx, "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })
		return l.Addr().String()
	}
	var landings []string
	direct := os.Getenv("TB_MODE") == "direct"
	names := []string{"a", "b", "c"}
	if direct {
		for _, b := range back {
			landings = append(landings, serve(NewServer(ctx, testToken, b, 8)))
		}
	} else {
		var routes []Route
		for i, b := range back {
			routes = append(routes, Route{Name: names[i], TCP: b})
		}
		landings = append(landings, serve(NewTunnelServer(ctx, testToken, routes, 8, SchedulerAuto)))
	}
	relays, addrs := tbRelays(t, ctx, landings)
	var sessions []*Session
	for _, a := range addrs {
		s, err := DialTunnel(ctx, a, testToken, SchedulerWeighted, caps)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err = s.WaitPaths(ctx, 8); err != nil {
			t.Fatal(err)
		}
		if v, _ := strconv.ParseFloat(os.Getenv("TB_LIMIT"), 64); v > 0 {
			s.LimitUpload(v)
		}
		sessions = append(sessions, s)
	}
	open := func(route int) (*Stream, error) {
		if direct {
			return sessions[route].OpenTCP(ctx)
		}
		return sessions[0].OpenRoute(ctx, names[route])
	}
	request := func(route int, kind byte, n int64) (*Stream, error) {
		st, err := open(route)
		if err != nil {
			return nil, err
		}
		var h [9]byte
		h[0] = kind
		binary.BigEndian.PutUint64(h[1:], uint64(n))
		_, err = st.Write(h[:])
		return st, err
	}
	time.Sleep(500 * time.Millisecond)
	small := func(route int) float64 {
		at := time.Now()
		size := 32768
		if v, _ := strconv.Atoi(os.Getenv("TB_SMALL")); v > 0 {
			size = v
		}
		st, err := request(route, 'D', int64(size))
		if err == nil {
			_, err = io.ReadFull(st, make([]byte, size))
		}
		if err != nil {
			t.Errorf("small request: %v", err)
			return -1
		}
		st.Close()
		return time.Since(at).Seconds() * 1000
	}
	pct := func(v []float64, p int) float64 {
		if len(v) == 0 {
			return -1
		}
		sort.Float64s(v)
		return v[min(len(v)-1, len(v)*p/100)]
	}
	var idle []float64
	for i := 0; i < 30; i++ {
		idle = append(idle, small(0))
		time.Sleep(20 * time.Millisecond)
	}
	streams, _ := strconv.Atoi(os.Getenv("TB_STREAMS"))
	seconds, _ := strconv.Atoi(os.Getenv("TB_SECONDS"))
	spread := os.Getenv("TB_SPREAD") != "" // divide the Streams over all routes
	upload := os.Getenv("TB_UP") != ""
	for i := 0; os.Getenv("TB_IDLE") != "" && i < 112; i++ { // open, unused connections
		st, err := request(i%len(back), 'D', 1)
		if err != nil {
			t.Fatal(err)
		}
		io.ReadFull(st, make([]byte, 1))
	}
	stop := time.Now().Add(time.Duration(seconds) * time.Second)
	start := time.Now()
	buckets := make([]atomic.Int64, seconds*5+5)
	fine := make([]atomic.Int64, seconds*50+100) // 20 ms each
	perRoute := make([]atomic.Int64, len(back))
	var errs, finished atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < streams; i++ {
		route := 0
		if spread {
			route = i % len(back)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			kind := byte('D')
			if upload {
				kind = 'U'
			}
			st, err := request(route, kind, 1<<40)
			if err != nil {
				errs.Add(1)
				return
			}
			defer st.Close()
			b := make([]byte, 65536)
			for time.Now().Before(stop) {
				var n int
				if upload {
					n, err = st.Write(b)
				} else {
					n, err = st.Read(b)
				}
				perRoute[route].Add(int64(n))
				if k := int(time.Since(start) / (20 * time.Millisecond)); k < len(fine) {
					fine[k].Add(int64(n))
				}
				if k := int(time.Since(start) / (200 * time.Millisecond)); k < len(buckets) {
					buckets[k].Add(int64(n))
				}
				if err != nil {
					errs.Add(1)
					return
				}
			}
			finished.Add(1)
		}()
	}
	// TB_STUCK holds one random line for this time, twice a second, like a TCP
	// connection waiting for a lost packet.
	if d, _ := time.ParseDuration(os.Getenv("TB_STUCK")); d > 0 {
		go func() {
			for time.Sleep(time.Second); time.Now().Before(stop); time.Sleep(500 * time.Millisecond) {
				relays[rand.Intn(len(relays))].stuck.Store(time.Now().Add(d).UnixNano())
			}
		}()
	}
	fail := os.Getenv("TB_FAIL")
	var mu sync.Mutex
	var loaded []float64
	var sw sync.WaitGroup
	for i := 0; time.Now().Before(stop.Add(-500 * time.Millisecond)); i++ {
		if time.Since(start) > 3*time.Second && fail != "" {
			if d, err := time.ParseDuration(fail); err == nil {
				for _, r := range relays {
					r.late.Store(int64(d))
				}
			} else if fail == "hole" {
				relays[3].hole.Store(true)
			} else {
				relays[3].rate.Store(1e6 / 8)
			}
			fail = ""
		}
		if time.Since(start) > time.Second {
			sw.Add(1)
			go func() {
				defer sw.Done()
				v := small(i % len(back))
				mu.Lock()
				loaded = append(loaded, v)
				mu.Unlock()
			}()
		}
		time.Sleep(50 * time.Millisecond)
	}
	wg.Wait()
	relays[3].hole.Store(false)
	relays[3].rate.Store(1e9)
	sw.Wait()
	mbps := func(from, to int) (v float64) {
		for i := from; i < to; i++ {
			v += float64(buckets[i].Load())
		}
		return v * 8 / 1e6 / (float64(to-from) / 5)
	}
	quiet, run, longest := 0, 0, 0
	for i := 50; i < seconds*50; i++ {
		if run++; fine[i].Load() > 200e6/8/50 {
			run = 0
		} else {
			quiet++
		}
		longest = max(longest, run)
	}
	t.Logf("TB quiet=%dms of %ds longest=%dms", 20*quiet, seconds-1, 20*longest)
	var ramp, routes []string
	for i := 0; i < 5; i++ {
		ramp = append(ramp, fmt.Sprintf("%.0f", mbps(i, i+1)))
	}
	for i := range perRoute {
		routes = append(routes, fmt.Sprintf("%.0f", float64(perRoute[i].Load())*8/1e6/float64(seconds)))
	}
	if len(buckets) > 20 {
		var secs []string
		for i := 0; i < seconds; i++ {
			secs = append(secs, fmt.Sprintf("%.0f", mbps(i*5, i*5+5)))
		}
		t.Logf("SECS %s", strings.Join(secs, " "))
	}
	var rtx uint64
	for _, s := range sessions {
		rtx += s.Snapshot().Retransmits
	}
	for _, x := range servers {
		for _, v := range x.Snapshots() {
			t.Logf("TB resent=%d", v.Retransmits)
			if v.FirstDataPriorityFrames > 100 {
				t.Logf("LANE promoted=%d fallbacks=%d", v.FirstDataPriorityFrames, v.FirstDataFairFallbacks)
			}
		}
	}
	t.Logf("TB total=%.0f steady=%.0f ramp200ms=[%s] routes=[%s] idle50=%.1f idle95=%.1f load50=%.0f load95=%.0f load_max=%.0f errs=%d done=%d rtx=%d", mbps(0, seconds*5), mbps(5, seconds*5), strings.Join(ramp, " "), strings.Join(routes, " "), pct(idle, 50), pct(idle, 95), pct(loaded, 50), pct(loaded, 95), pct(loaded, 100), errs.Load(), finished.Load(), rtx)
}
