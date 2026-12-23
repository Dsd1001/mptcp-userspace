//go:build windows

package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testTunnelConfig() tunnelConfig {
	var c tunnelConfig
	c.SchemaVersion, c.Kind, c.Name = 4, "tunnel", "HK"
	c.Tunnel.TransportKey, c.Tunnel.Revision = strings.Repeat("11", 32), "t1"
	c.Tunnel.Relays = []Relay{{Host: "192.0.2.1", Port: 8849}}
	c.Landings.Revision = "l2"
	c.Landings.Entries = []landingEntry{{Route: "a", Name: "A", ListenPort: 1081}, {Route: "b", ListenPort: 1082}}
	return c
}

func TestParseTunnelRejectsOtherDocuments(t *testing.T) {
	for _, text := range []string{"", "[]", `{"schema_version":1}`, `{"schema_version":4,"kind":"landings"}`} {
		if _, err := parseTunnel([]byte(text)); err == nil {
			t.Errorf("%q accepted", text)
		}
	}
}

func TestEngineInputLeavesOutDisabledLandings(t *testing.T) {
	c := testTunnelConfig()
	raw, err := c.engineInput([]landingEntry{{Route: "local-1", ListenPort: 1090, Address: "192.0.2.9:22"}, {Route: "local-2", ListenPort: 1091, Address: "192.0.2.9:23"}}, []string{"a", "gone", "local-2"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseTunnel(raw)
	if err != nil || len(got.Landings.Entries) != 1 || got.Landings.Entries[0].Route != "b" {
		t.Fatalf("%+v %v", got.Landings, err)
	}
	var sent tunnelConfig
	if json.Unmarshal(raw, &sent) != nil || len(sent.Local) != 1 || sent.Local[0].Address != "192.0.2.9:22" || got.Local != nil {
		t.Fatalf("local landings: %+v", sent.Local)
	}
	if len(c.Landings.Entries) != 2 {
		t.Fatal("the saved configuration was changed")
	}
}

func TestMeasuredRates(t *testing.T) {
	last := EngineEvent{Kind: "listening", Received: 1000, PathStats: []PathMetric{{ID: 1, Received: 1000}, {ID: 2, Received: 900}}}
	next := EngineEvent{Kind: "stats", Received: 5000, PathStats: []PathMetric{{ID: 1, Received: 5000}, {ID: 2, Received: 10}, {ID: 3, Received: 7}}}
	next.measure(last, 2*time.Second)
	if next.DownRate != 2000 || next.PathStats[0].DownRate != 2000 || next.PathStats[1].DownRate != 0 || next.PathStats[2].DownRate != 0 {
		t.Fatalf("%+v", next)
	}
}

func TestAutostartCommandQuotesExecutablePath(t *testing.T) {
	path := `C:\Users\Test User\MPTCP Desk\MPTCP-Desk-Windows.exe`
	got := autostartCommand(path)
	want := `"` + path + `" --background`
	if got != want {
		t.Fatalf("autostartCommand=%q want %q", got, want)
	}
	if strings.Contains(got, `\"`) {
		t.Fatalf("autostart command contains literal backslash-quote: %q", got)
	}
}

func TestDPAPIRoundTrip(t *testing.T) {
	secret := "transport-key-should-not-be-plaintext"
	ciphertext, err := protectString(secret)
	if err != nil {
		t.Fatal(err)
	}
	if ciphertext == "" || strings.Contains(ciphertext, secret) {
		t.Fatalf("unexpected DPAPI ciphertext %q", ciphertext)
	}
	plaintext, err := unprotectString(ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	if plaintext != secret {
		t.Fatalf("round trip = %q, want %q", plaintext, secret)
	}
}

func TestProvisioningEncryptedEnvelope(t *testing.T) {
	tokenBytes := bytesRepeat(0x23, 32)
	token := hex.EncodeToString(tokenBytes)
	c := testTunnelConfig()
	c.ID = "x"
	document := func(kind, id string) []byte {
		d := c
		d.Kind, d.ID = kind, id
		payload, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return encryptProvisioningForTest(t, payload, tokenBytes)
	}
	documents := map[string][]byte{"tunnel": document("tunnel", "x"), "landing": document("landings", "x"), "other": document("landings", "y")}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, token) {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(documents[strings.Split(r.URL.Path, "/")[2]])
	}))
	defer srv.Close()

	at := func(kind string) string { return srv.URL + "/v1/" + kind + "/" + token }
	got, err := fetchTunnel(provisioningURLs{at("tunnel"), at("landing")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != "tunnel" || got.Name != "HK" || len(got.Landings.Entries) != 2 {
		t.Fatalf("unexpected document: %+v", got)
	}
	for _, bad := range []provisioningURLs{{at("landing"), at("tunnel")}, {at("tunnel"), at("other")}, {at("tunnel"), at("tunnel")}} {
		if _, err := fetchTunnel(bad); err == nil {
			t.Fatal("accepted URLs that do not belong together")
		}
	}
}

func TestProvisioningRejectsPublicHTTP(t *testing.T) {
	if _, err := validateProvisioningURL("http://example.com/v1/tunnel/" + strings.Repeat("0", 64)); err == nil {
		t.Fatal("public HTTP provisioning URL accepted")
	}
	if _, err := validateProvisioningURL("http://127.0.0.1/v1/tunnel/" + strings.Repeat("0", 64)); err != nil {
		t.Fatalf("loopback HTTP provisioning rejected: %v", err)
	}
}

func TestRemoteRootRequiresHTTPSExceptLoopback(t *testing.T) {
	if _, err := validateRemoteRoot("http://example.com"); err == nil {
		t.Fatal("public HTTP remote root accepted")
	}
	if _, err := validateRemoteRoot("http://localhost:8080"); err != nil {
		t.Fatalf("localhost remote root rejected: %v", err)
	}
}

func TestVersionComparison(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1.1.2", "1.1.1", 1}, {"1.1.1", "1.1.1", 0}, {"1.0.9", "1.1.0", -1}, {"v2.0.0", "1.9.9", 1},
	} {
		got := compareVersions(tc.a, tc.b)
		if (got < 0 && tc.want >= 0) || (got > 0 && tc.want <= 0) || (got == 0 && tc.want != 0) {
			t.Fatalf("compareVersions(%q,%q)=%d want sign %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestUpdateManifestValidation(t *testing.T) {
	sig := base64.StdEncoding.EncodeToString(make([]byte, 64))
	good := windowsUpdateManifest{Version: "9.9.9", URL: "https://example.com/update.exe", SHA256: strings.Repeat("a", 64), Size: 123, Signature: sig}
	if err := validateUpdateManifest(good); err != nil {
		t.Fatal(err)
	}
	good.URL = "http://example.com/update.exe"
	if err := validateUpdateManifest(good); err == nil {
		t.Fatal("HTTP update URL accepted")
	}
}

func encryptProvisioningForTest(t *testing.T, payload, token []byte) []byte {
	t.Helper()
	mac := hmac.New(sha256.New, token)
	_, _ = mac.Write([]byte("mpx-provision-config-envelope-v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := bytesRepeat(0x42, gcm.NonceSize())
	sealed := gcm.Seal(nil, nonce, payload, []byte("mpx-provision-envelope-v1"))
	data, err := json.Marshal(encryptedEnvelope{V: 1, N: base64.RawURLEncoding.EncodeToString(nonce), D: base64.RawURLEncoding.EncodeToString(sealed)})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func bytesRepeat(v byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = v
	}
	return out
}
