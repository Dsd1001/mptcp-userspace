package main

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tunnelApp(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	ds, _ := newDeviceStore(filepath.Join(dir, "devices.json"))
	path := filepath.Join(dir, "tunnels.json")
	ts, err := newTunnelStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{devices: ds, tunnels: ts, adminUser: "admin", adminPass: "secret"}
	srv := httptest.NewServer(a.handler())
	t.Cleanup(srv.Close)
	return srv, path
}

func call(t *testing.T, srv *httptest.Server, method, path string, in, out any, want int) string {
	t.Helper()
	resp := adminJSON(t, srv.Client(), method, srv.URL+path, in)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatal(err)
		}
	}
	return string(body)
}

func fetchPayload(t *testing.T, srv *httptest.Server, url string, out any) string {
	t.Helper()
	resp, err := srv.Client().Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %d", url, resp.StatusCode)
	}
	var plain json.RawMessage
	decodeEncryptedForTest(t, url[strings.LastIndex(url, "/")+1:], resp.Body, &plain)
	if err := json.Unmarshal(plain, out); err != nil {
		t.Fatal(err)
	}
	return string(plain)
}

func testTunnel() tunnelInput {
	d := 100.0
	return tunnelInput{Name: "HK", Tunnel: tunnelPart{TransportKey: strings.Repeat("ab", 32), SchedulerMode: "weighted",
		Relays: []relay{{Host: "192.0.2.1", Port: 8849, DownloadMbps: &d}, {Host: "192.0.2.2", Port: 8849, DownloadMbps: &d}}}}
}

func TestTunnelFlow(t *testing.T) {
	srv, path := tunnelApp(t)
	var v adminTunnel
	call(t, srv, "POST", "/admin/api/tunnels", testTunnel(), &v, 201)
	base := "/admin/api/tunnels/" + v.ID
	call(t, srv, "POST", base+"/landings", landingInput{Name: "HKT", Address: "hkt.example.com:8443", UDP: true, ListenPort: 11002, Enabled: true}, &v, 201)
	call(t, srv, "POST", base+"/landings", landingInput{Name: "off", Address: "203.0.113.9:1", ListenPort: 11003}, &v, 201)
	if v.TunnelRevision != 1 || v.LandingRevision != 3 || v.ExitSeen != nil {
		t.Fatalf("revisions: %+v", v)
	}

	var c, tn clientPayload
	plain := fetchPayload(t, srv, v.TunnelURL, &tn)
	if tn.SchemaVersion != 4 || tn.Kind != "tunnel" || tn.Landings != nil || tn.Tunnel == nil || len(tn.Tunnel.Relays) != 2 {
		t.Fatalf("tunnel payload: %s", plain)
	}
	plain = fetchPayload(t, srv, v.LandingURL, &c)
	if strings.Contains(plain, "transport_key") || c.ID != tn.ID {
		t.Fatalf("landing payload: %s", plain)
	}
	if c.SchemaVersion != 4 || c.Kind != "landings" || c.Tunnel != nil || c.Landings == nil || len(c.Landings.Entries) != 1 || c.Landings.Entries[0].ListenPort != 11002 || !c.Landings.Entries[0].UDP {
		t.Fatalf("client payload: %s", plain)
	}
	if strings.Contains(plain, "example.com") || strings.Contains(plain, "8443") {
		t.Fatalf("a client received a destination: %s", plain)
	}
	var e exitPayload
	fetchPayload(t, srv, v.ExitURL, &e)
	if e.Kind != "tunnel_exit" || len(e.Routes) != 1 || e.Routes[0].TCP != "hkt.example.com:8443" || e.Routes[0].UDP != "hkt.example.com:8443" || e.Routes[0].Name != c.Landings.Entries[0].Route {
		t.Fatalf("exit payload: %+v", e)
	}
	// No token opens another document.
	for _, url := range []string{strings.Replace(v.TunnelURL, "/tunnel/", "/exit/", 1), strings.Replace(v.TunnelURL, "/tunnel/", "/landing/", 1),
		strings.Replace(v.LandingURL, "/landing/", "/exit/", 1), strings.Replace(v.LandingURL, "/landing/", "/tunnel/", 1), strings.Replace(v.ExitURL, "/exit/", "/tunnel/", 1)} {
		if resp, _ := srv.Client().Get(url); resp.StatusCode != 404 {
			t.Fatalf("crossed token: %d", resp.StatusCode)
		}
	}

	// Each part has its own revision; an unchanged save moves neither.
	route := v.Landings[0].Route
	in := landingInput{Name: "HKT", Address: "new.example.com:8443", UDP: true, ListenPort: 11002, Enabled: true}
	call(t, srv, "PUT", base+"/landings/"+route, in, &v, 200)
	call(t, srv, "PUT", base+"/landings/"+route, in, &v, 200)
	if v.TunnelRevision != 1 || v.LandingRevision != 4 || v.ExitSeen == nil || v.ExitSeen.Revision == v.ExitRevision {
		t.Fatalf("landing change: %+v", v)
	}
	next := testTunnel()
	call(t, srv, "PUT", base, next, &v, 200)
	next.Tunnel.Relays = next.Tunnel.Relays[:1]
	call(t, srv, "PUT", base, next, &v, 200)
	if v.TunnelRevision != 2 || v.LandingRevision != 4 {
		t.Fatalf("tunnel change: %+v", v)
	}

	old := v
	call(t, srv, "POST", base+"/rotate/tunnel", nil, &v, 200)
	if v.TunnelURL == old.TunnelURL || v.LandingURL != old.LandingURL || v.ExitURL != old.ExitURL {
		t.Fatal("rotate changed the wrong address")
	}
	call(t, srv, "POST", base+"/rotate/landing", nil, &v, 200)
	call(t, srv, "POST", base+"/rotate/exit", nil, &v, 200)
	if v.ExitURL == old.ExitURL || v.LandingURL == old.LandingURL {
		t.Fatal("address was not rotated")
	}
	call(t, srv, "POST", base+"/rotate/other", nil, nil, 405)

	// The alias only makes the client URLs readable; the token stays required.
	alias, bad := "HK-1", "a/b"
	plainURL := v.TunnelURL
	next.APIAlias = &bad
	call(t, srv, "PUT", base, next, nil, 400)
	next.APIAlias = &alias
	call(t, srv, "PUT", base, next, &v, 200)
	next.APIAlias = nil
	call(t, srv, "PUT", base, next, &v, 200)
	if v.TunnelRevision != 2 || !strings.Contains(v.TunnelURL, "/v1/tunnel/hk-1/") || !strings.Contains(v.LandingURL, "/v1/landing/hk-1/") || strings.Contains(v.ExitURL, "hk-1") {
		t.Fatalf("alias: %+v", v)
	}
	fetchPayload(t, srv, v.TunnelURL, &tn)
	fetchPayload(t, srv, v.LandingURL, &c)
	for _, url := range []string{plainURL, srv.URL + "/v1/tunnel/hk-1", srv.URL + "/v1/tunnel/hk-1/"} {
		if resp, _ := srv.Client().Get(url); resp.StatusCode != 404 {
			t.Fatalf("%d for an incomplete address", resp.StatusCode)
		}
	}

	var d adminDevice
	call(t, srv, "POST", "/admin/api/devices", adminDeviceInput{Name: "Mac", TunnelID: v.ID, DesiredState: "running"}, &d, 201)
	call(t, srv, "POST", "/admin/api/devices", adminDeviceInput{Name: "Mac", TunnelID: "missing", DesiredState: "running"}, nil, 400)

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("tunnel file: %v %v", info, err)
	}
	again, err := newTunnelStore(path)
	if err != nil || len(again.list()) != 1 || len(again.list()[0].Landings) != 2 {
		t.Fatalf("reload: %v", err)
	}
	call(t, srv, "DELETE", base+"/landings/"+route, nil, &v, 200)
	call(t, srv, "DELETE", base+"/landings/"+route, nil, nil, 404)
	call(t, srv, "DELETE", base, nil, nil, 204)
}

func TestTunnelRejects(t *testing.T) {
	srv, _ := tunnelApp(t)
	for name, edit := range map[string]func(*tunnelInput){
		"name": func(i *tunnelInput) { i.Name = " " }, "key": func(i *tunnelInput) { i.Tunnel.TransportKey = "x" },
		"no relays": func(i *tunnelInput) { i.Tunnel.Relays = nil }, "domain relay": func(i *tunnelInput) { i.Tunnel.Relays[0].Host = "a.example.com" },
		"repeated": func(i *tunnelInput) { i.Tunnel.Relays[1].Host = "192.0.2.1" }, "capacity": func(i *tunnelInput) { i.Tunnel.Relays[0].DownloadMbps = nil },
		"scheduler": func(i *tunnelInput) { i.Tunnel.SchedulerMode = "fast" },
	} {
		in := testTunnel()
		edit(&in)
		t.Log(name)
		call(t, srv, "POST", "/admin/api/tunnels", in, nil, 400)
	}
	var v adminTunnel
	call(t, srv, "POST", "/admin/api/tunnels", testTunnel(), &v, 201)
	good := landingInput{Name: "a", Address: "a.example.com:1", ListenPort: 11001, Enabled: true}
	call(t, srv, "POST", "/admin/api/tunnels/"+v.ID+"/landings", good, nil, 201)
	call(t, srv, "POST", "/admin/api/tunnels/"+v.ID+"/landings", good, nil, 400) // same port
	for _, address := range []string{"", "a.example.com", "http://a.example.com:1", "0.0.0.0:1", "a.example.com:0"} {
		in := good
		in.Address, in.ListenPort = address, 11009
		call(t, srv, "POST", "/admin/api/tunnels/"+v.ID+"/landings", in, nil, 400)
	}
}
