package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A tunnel is the 2.0 configuration. It has two parts with their own revision:
// the tunnel itself (Relays, key, scheduler) and the landings behind its exit.
// Clients fetch each part from its own URL and receive only names and local
// ports; the exit receives the destinations.

const (
	maxTunnels  = 64
	maxLandings = 32
)

type tunnelPart struct {
	TransportKey  string  `json:"transport_key"`
	SchedulerMode string  `json:"scheduler_mode"`
	Relays        []relay `json:"relays"`
}

type landing struct {
	Route      string `json:"route"`
	Name       string `json:"name"`
	Address    string `json:"address"`
	UDP        bool   `json:"udp"`
	UDPAddress string `json:"udp_address,omitempty"`
	ListenPort int    `json:"listen_port"`
	Enabled    bool   `json:"enabled"`
}

type tunnelRecord struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Token           string     `json:"token"`
	LandingToken    string     `json:"landing_token"`
	ExitToken       string     `json:"exit_token"`
	APIAlias        string     `json:"api_alias,omitempty"`
	TunnelRevision  uint64     `json:"tunnel_revision"`
	LandingRevision uint64     `json:"landing_revision"`
	UpdatedAt       time.Time  `json:"updated_at"`
	Tunnel          tunnelPart `json:"tunnel"`
	Landings        []landing  `json:"landings"`
}

type tunnelInput struct {
	Name     string     `json:"name"`
	APIAlias *string    `json:"api_alias,omitempty"`
	Tunnel   tunnelPart `json:"tunnel"`
}

type landingInput struct {
	Name       string `json:"name"`
	Address    string `json:"address"`
	UDP        bool   `json:"udp"`
	UDPAddress string `json:"udp_address"`
	ListenPort int    `json:"listen_port"`
	Enabled    bool   `json:"enabled"`
}

type exitSeen struct {
	At       time.Time `json:"at"`
	Revision string    `json:"revision"`
}

type adminTunnel struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	TunnelRevision  uint64     `json:"tunnel_revision"`
	LandingRevision uint64     `json:"landing_revision"`
	UpdatedAt       time.Time  `json:"updated_at"`
	APIAlias        string     `json:"api_alias"`
	TunnelURL       string     `json:"tunnel_url"`
	LandingURL      string     `json:"landing_url"`
	ExitURL         string     `json:"exit_url"`
	ExitRevision    string     `json:"exit_revision"`
	ExitSeen        *exitSeen  `json:"exit_seen,omitempty"`
	Tunnel          tunnelPart `json:"tunnel"`
	Landings        []landing  `json:"landings"`
}

type clientTunnel struct {
	Revision string `json:"revision"`
	tunnelPart
}

type clientEntry struct {
	Route      string `json:"route"`
	Name       string `json:"name"`
	ListenPort int    `json:"listen_port"`
	UDP        bool   `json:"udp,omitempty"`
}

type clientLandings struct {
	Revision string        `json:"revision"`
	Entries  []clientEntry `json:"entries"`
}

// clientPayload is one of two documents: kind "tunnel" or kind "landings". The
// shared id lets a client notice two URLs that do not belong together.
type clientPayload struct {
	SchemaVersion int             `json:"schema_version"`
	Kind          string          `json:"kind"`
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Tunnel        *clientTunnel   `json:"tunnel,omitempty"`
	Landings      *clientLandings `json:"landings,omitempty"`
}

type exitRoute struct {
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	TCP   string `json:"tcp"`
	UDP   string `json:"udp,omitempty"`
}

type exitPayload struct {
	SchemaVersion int         `json:"schema_version"`
	Kind          string      `json:"kind"`
	Revision      string      `json:"revision"`
	TransportKey  string      `json:"transport_key"`
	Routes        []exitRoute `json:"routes"`
}

func (r tunnelRecord) clientTunnel() clientPayload {
	return clientPayload{SchemaVersion: 4, Kind: "tunnel", ID: r.ID, Name: r.Name,
		Tunnel: &clientTunnel{Revision: fmt.Sprintf("t%d", r.TunnelRevision), tunnelPart: r.Tunnel}}
}

func (r tunnelRecord) clientLandings() clientPayload {
	p := clientPayload{SchemaVersion: 4, Kind: "landings", ID: r.ID, Name: r.Name,
		Landings: &clientLandings{Revision: fmt.Sprintf("l%d", r.LandingRevision), Entries: []clientEntry{}}}
	for _, l := range r.Landings {
		if l.Enabled {
			p.Landings.Entries = append(p.Landings.Entries, clientEntry{Route: l.Route, Name: l.Name, ListenPort: l.ListenPort, UDP: l.UDP})
		}
	}
	return p
}

func (r tunnelRecord) exitRevision() string {
	return fmt.Sprintf("t%d-l%d", r.TunnelRevision, r.LandingRevision)
}

func (r tunnelRecord) exit() exitPayload {
	p := exitPayload{SchemaVersion: 1, Kind: "tunnel_exit", Revision: r.exitRevision(), TransportKey: r.Tunnel.TransportKey, Routes: []exitRoute{}}
	for _, l := range r.Landings {
		if !l.Enabled {
			continue
		}
		out := exitRoute{Name: l.Route, Label: l.Name, TCP: l.Address}
		if l.UDP {
			if out.UDP = l.UDPAddress; out.UDP == "" {
				out.UDP = l.Address
			}
		}
		p.Routes = append(p.Routes, out)
	}
	return p
}

func validName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return "", errors.New("名称需要 1-128 字节")
	}
	return name, nil
}

func normalizeTunnel(t tunnelPart) (tunnelPart, error) {
	t.TransportKey = strings.ToLower(strings.TrimSpace(t.TransportKey))
	if raw, err := hex.DecodeString(t.TransportKey); err != nil || len(raw) != 32 {
		return t, errors.New("隧道密钥必须是 64 位十六进制")
	}
	switch t.SchedulerMode {
	case "":
		t.SchedulerMode = "weighted"
	case "auto", "aggregate", "protect", "weighted":
	default:
		return t, errors.New("调度策略无效")
	}
	if len(t.Relays) < 1 || len(t.Relays) > 8 {
		return t, errors.New("需要 1-8 台 Relay")
	}
	relays := make([]relay, len(t.Relays))
	seen := map[string]bool{}
	for i, r := range t.Relays {
		ip, err := netip.ParseAddr(strings.TrimSpace(r.Host))
		if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.As4()[0] >= 224 {
			return t, fmt.Errorf("Relay %d 需要填写 IPv4 地址", i+1)
		}
		if r.Port < 1 || r.Port > 65535 {
			return t, fmt.Errorf("Relay %d 端口无效", i+1)
		}
		r.Host = ip.String()
		id := net.JoinHostPort(r.Host, strconv.Itoa(r.Port))
		if seen[id] {
			return t, fmt.Errorf("Relay %d 与前面的重复", i+1)
		}
		seen[id] = true
		if !validMbps(r.DownloadMbps) || !validMbps(r.UploadMbps) {
			return t, fmt.Errorf("Relay %d 带宽需要在 0.1-6553.5 Mbps 之间，最多一位小数", i+1)
		}
		if t.SchedulerMode == "weighted" && r.DownloadMbps == nil {
			return t, fmt.Errorf("Relay %d 需要填写下行 Mbps", i+1)
		}
		relays[i] = r
	}
	t.Relays = relays
	return t, nil
}

var domainPattern = regexp.MustCompile(`^([A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z][A-Za-z0-9-]{0,61}[A-Za-z0-9]\.?$`)

// validDestination follows the rules of the Landing that will use it.
func validDestination(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("需要 IP:端口 或 域名:端口")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return errors.New("端口无效")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsUnspecified() || ip.IsMulticast() {
			return errors.New("IP 不是可连接的地址")
		}
		return nil
	}
	if host != "localhost" && (len(host) > 253 || !domainPattern.MatchString(host)) {
		return errors.New("需要 IP:端口 或 域名:端口")
	}
	return nil
}

func (in landingInput) landing(route string) (landing, error) {
	l := landing{Route: route, Address: strings.TrimSpace(in.Address), UDP: in.UDP, UDPAddress: strings.TrimSpace(in.UDPAddress), ListenPort: in.ListenPort, Enabled: in.Enabled}
	var err error
	if l.Name, err = validName(in.Name); err != nil {
		return l, err
	}
	if err = validDestination(l.Address); err != nil {
		return l, fmt.Errorf("落地地址：%w", err)
	}
	if !l.UDP {
		l.UDPAddress = ""
	} else if l.UDPAddress != "" {
		if err = validDestination(l.UDPAddress); err != nil {
			return l, fmt.Errorf("UDP 地址：%w", err)
		}
	}
	if l.ListenPort < 1024 || l.ListenPort > 65535 {
		return l, errors.New("本地端口需要在 1024-65535 之间")
	}
	return l, nil
}

func (r tunnelRecord) validate() error {
	if len(r.Landings) > maxLandings {
		return fmt.Errorf("每条隧道最多 %d 个落地", maxLandings)
	}
	ports := map[int]string{}
	for _, l := range r.Landings {
		if other, used := ports[l.ListenPort]; used {
			return fmt.Errorf("本地端口 %d 已被落地「%s」使用", l.ListenPort, other)
		}
		ports[l.ListenPort] = l.Name
	}
	for i, r := range r.Tunnel.Relays {
		if strings.HasPrefix(r.Host, "127.") && ports[r.Port] != "" {
			return fmt.Errorf("Relay %d 指向了本地端口 %d", i+1, r.Port)
		}
	}
	return nil
}

type tunnelStore struct {
	mu      sync.RWMutex
	path    string
	records map[string]tunnelRecord
	seen    map[string]exitSeen
}

func newTunnelStore(path string) (*tunnelStore, error) {
	s := &tunnelStore{path: path, records: map[string]tunnelRecord{}, seen: map[string]exitSeen{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0o600); err != nil {
		return nil, fmt.Errorf("secure tunnel file permissions: %w", err)
	}
	var rows []tunnelRecord
	if err = json.Unmarshal(data, &rows); err != nil {
		return nil, fmt.Errorf("decode tunnel file: %w", err)
	}
	tokens := map[string]bool{}
	for _, r := range rows {
		for _, token := range []string{r.Token, r.LandingToken, r.ExitToken} {
			if r.ID == "" || len(token) != 64 || tokens[token] {
				return nil, errors.New("tunnel file contains an invalid or repeated identity")
			}
			tokens[token] = true
		}
		if _, err = normalizeTunnel(r.Tunnel); err == nil {
			err = r.validate()
		}
		if err != nil {
			return nil, fmt.Errorf("tunnel %s: %w", r.ID, err)
		}
		s.records[r.ID] = r
	}
	return s, nil
}

func (s *tunnelStore) saveLocked() error {
	data, err := json.MarshalIndent(s.rowsLocked(), "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err = os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err = os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *tunnelStore) rowsLocked() []tunnelRecord {
	rows := make([]tunnelRecord, 0, len(s.records))
	for _, r := range s.records {
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Name != rows[j].Name {
			return rows[i].Name < rows[j].Name
		}
		return rows[i].ID < rows[j].ID
	})
	return rows
}

// putLocked stores r, or nothing if the file cannot be written.
func (s *tunnelStore) putLocked(r tunnelRecord) (tunnelRecord, error) {
	if err := r.validate(); err != nil {
		return tunnelRecord{}, err
	}
	old, existed := s.records[r.ID]
	r.UpdatedAt = time.Now().UTC()
	s.records[r.ID] = r
	if err := s.saveLocked(); err != nil {
		if existed {
			s.records[r.ID] = old
		} else {
			delete(s.records, r.ID)
		}
		return tunnelRecord{}, err
	}
	return r, nil
}

func (s *tunnelStore) list() []tunnelRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rowsLocked()
}

func (s *tunnelStore) get(id string) (tunnelRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.records[id]
	return r, ok
}

// The three documents of a tunnel, by the first part of their URL.
const (
	docTunnel  = "tunnel"
	docLanding = "landing"
	docExit    = "exit"
)

func (r *tunnelRecord) token(doc string) *string {
	switch doc {
	case docLanding:
		return &r.LandingToken
	case docExit:
		return &r.ExitToken
	}
	return &r.Token
}

// path is what follows /v1/{doc}/: the optional readable alias and the token.
func (r tunnelRecord) path(doc string) string {
	if r.APIAlias != "" && doc != docExit {
		return r.APIAlias + "/" + *r.token(doc)
	}
	return *r.token(doc)
}

func (s *tunnelStore) byPath(doc, path string) (tunnelRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.records {
		if r.path(doc) == path {
			return r, true
		}
	}
	return tunnelRecord{}, false
}

func (s *tunnelStore) sawExit(id, revision string) {
	s.mu.Lock()
	s.seen[id] = exitSeen{At: time.Now().UTC(), Revision: revision}
	s.mu.Unlock()
}

func (s *tunnelStore) exitSeen(id string) *exitSeen {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if e, ok := s.seen[id]; ok {
		return &e
	}
	return nil
}

func (s *tunnelStore) create(in tunnelInput) (tunnelRecord, error) {
	r := tunnelRecord{TunnelRevision: 1, LandingRevision: 1, Landings: []landing{}}
	var err error
	if r.Name, err = validName(in.Name); err != nil {
		return r, err
	}
	if r.Tunnel, err = normalizeTunnel(in.Tunnel); err != nil {
		return r, err
	}
	if r.ID, err = randomHex(8); err != nil {
		return r, err
	}
	if in.APIAlias != nil {
		if r.APIAlias, err = normalizeAPIAlias(*in.APIAlias); err != nil {
			return r, err
		}
	}
	for _, doc := range []string{docTunnel, docLanding, docExit} {
		if *r.token(doc), err = randomHex(32); err != nil {
			return r, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.records) >= maxTunnels {
		return r, fmt.Errorf("最多 %d 条隧道", maxTunnels)
	}
	return s.putLocked(r)
}

// change edits a copy, so a refused change leaves the stored record alone.
func (s *tunnelStore) change(id string, edit func(*tunnelRecord) error) (tunnelRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.records[id]
	if !ok {
		return r, os.ErrNotExist
	}
	r.Landings = append([]landing{}, r.Landings...)
	if err := edit(&r); err != nil {
		return tunnelRecord{}, err
	}
	return s.putLocked(r)
}

func (s *tunnelStore) update(id string, in tunnelInput) (tunnelRecord, error) {
	name, err := validName(in.Name)
	if err != nil {
		return tunnelRecord{}, err
	}
	part, err := normalizeTunnel(in.Tunnel)
	if err != nil {
		return tunnelRecord{}, err
	}
	var alias string
	if in.APIAlias != nil {
		if alias, err = normalizeAPIAlias(*in.APIAlias); err != nil {
			return tunnelRecord{}, err
		}
	}
	return s.change(id, func(r *tunnelRecord) error {
		if in.APIAlias != nil {
			r.APIAlias = alias
		}
		if !reflect.DeepEqual(part, r.Tunnel) {
			r.TunnelRevision++
		}
		r.Name, r.Tunnel = name, part
		return nil
	})
}

func (s *tunnelStore) rotate(id, doc string) (tunnelRecord, error) {
	token, err := randomHex(32)
	if err != nil {
		return tunnelRecord{}, err
	}
	return s.change(id, func(r *tunnelRecord) error {
		*r.token(doc) = token
		return nil
	})
}

func (s *tunnelStore) delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.records[id]
	if !ok {
		return os.ErrNotExist
	}
	delete(s.records, id)
	if err := s.saveLocked(); err != nil {
		s.records[id] = old
		return err
	}
	delete(s.seen, id)
	return nil
}

func (s *tunnelStore) addLanding(id string, in landingInput) (tunnelRecord, error) {
	suffix, err := randomHex(4)
	if err != nil {
		return tunnelRecord{}, err
	}
	l, err := in.landing("l" + suffix)
	if err != nil {
		return tunnelRecord{}, err
	}
	return s.change(id, func(r *tunnelRecord) error {
		for _, have := range r.Landings {
			if have.Route == l.Route {
				return errors.New("请重试")
			}
		}
		r.Landings = append(r.Landings, l)
		r.LandingRevision++
		return nil
	})
}

func (s *tunnelStore) updateLanding(id, route string, in landingInput) (tunnelRecord, error) {
	l, err := in.landing(route)
	if err != nil {
		return tunnelRecord{}, err
	}
	return s.change(id, func(r *tunnelRecord) error {
		for i := range r.Landings {
			if r.Landings[i].Route == route {
				if r.Landings[i] != l {
					r.Landings[i] = l
					r.LandingRevision++
				}
				return nil
			}
		}
		return os.ErrNotExist
	})
}

func (s *tunnelStore) deleteLanding(id, route string) (tunnelRecord, error) {
	return s.change(id, func(r *tunnelRecord) error {
		for i := range r.Landings {
			if r.Landings[i].Route == route {
				r.Landings = append(r.Landings[:i], r.Landings[i+1:]...)
				r.LandingRevision++
				return nil
			}
		}
		return os.ErrNotExist
	})
}

func (a *app) tunnelURL(r *http.Request, rec tunnelRecord, doc string) string {
	return a.baseURL(r) + "/v1/" + doc + "/" + rec.path(doc)
}

func (a *app) adminTunnelView(r *http.Request, rec tunnelRecord) adminTunnel {
	return adminTunnel{ID: rec.ID, Name: rec.Name, TunnelRevision: rec.TunnelRevision, LandingRevision: rec.LandingRevision, UpdatedAt: rec.UpdatedAt,
		APIAlias: rec.APIAlias, TunnelURL: a.tunnelURL(r, rec, docTunnel), LandingURL: a.tunnelURL(r, rec, docLanding), ExitURL: a.tunnelURL(r, rec, docExit), ExitRevision: rec.exitRevision(), ExitSeen: a.tunnels.exitSeen(rec.ID),
		Tunnel: rec.Tunnel, Landings: rec.Landings}
}

// publicTunnel serves one of the three documents of a tunnel.
func (a *app) publicTunnel(doc string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if a.tunnels == nil {
			http.NotFound(w, r)
			return
		}
		rec, ok := a.tunnels.byPath(doc, strings.TrimPrefix(r.URL.Path, "/v1/"+doc+"/"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		var payload any
		switch doc {
		case docTunnel:
			payload = rec.clientTunnel()
		case docLanding:
			payload = rec.clientLandings()
		default:
			payload = rec.exit()
			a.tunnels.sawExit(rec.ID, rec.exitRevision())
		}
		w.Header().Set("Pragma", "no-cache")
		if err := writeEncryptedJSON(w, http.StatusOK, *rec.token(doc), payload); err != nil {
			http.Error(w, "encrypt configuration", http.StatusInternalServerError)
		}
	}
}

func (a *app) adminTunnels(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		out := []adminTunnel{}
		for _, rec := range a.tunnels.list() {
			out = append(out, a.adminTunnelView(r, rec))
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var in tunnelInput
		if err := decodeJSON(r, &in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rec, err := a.tunnels.create(in)
		a.answerTunnel(w, r, http.StatusCreated, rec, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *app) answerTunnel(w http.ResponseWriter, r *http.Request, status int, rec tunnelRecord, err error) {
	switch {
	case errors.Is(err, os.ErrNotExist):
		http.NotFound(w, r)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		writeJSON(w, status, a.adminTunnelView(r, rec))
	}
}

func (a *app) adminTunnelByID(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/admin/api/tunnels/"), "/"), "/")
	id, rest := parts[0], parts[1:]
	var rec tunnelRecord
	var err error
	status := http.StatusOK
	switch {
	case len(rest) == 0 && r.Method == http.MethodPut:
		var in tunnelInput
		if err = decodeJSON(r, &in); err == nil {
			rec, err = a.tunnels.update(id, in)
		}
	case len(rest) == 0 && r.Method == http.MethodDelete:
		if err = a.tunnels.delete(id); err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	case len(rest) == 2 && rest[0] == "rotate" && (rest[1] == docTunnel || rest[1] == docLanding || rest[1] == docExit) && r.Method == http.MethodPost:
		rec, err = a.tunnels.rotate(id, rest[1])
	case len(rest) == 1 && rest[0] == "landings" && r.Method == http.MethodPost:
		var in landingInput
		if err = decodeJSON(r, &in); err == nil {
			status = http.StatusCreated
			rec, err = a.tunnels.addLanding(id, in)
		}
	case len(rest) == 2 && rest[0] == "landings" && r.Method == http.MethodPut:
		var in landingInput
		if err = decodeJSON(r, &in); err == nil {
			rec, err = a.tunnels.updateLanding(id, rest[1], in)
		}
	case len(rest) == 2 && rest[0] == "landings" && r.Method == http.MethodDelete:
		rec, err = a.tunnels.deleteLanding(id, rest[1])
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	a.answerTunnel(w, r, status, rec, err)
}
