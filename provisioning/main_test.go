package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func decodeEncryptedForTest(t *testing.T, token string, r io.Reader, out any) encryptedEnvelope {
	t.Helper()
	var envelope encryptedEnvelope
	if err := json.NewDecoder(r).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Version != 1 || envelope.Nonce == "" || envelope.Data == "" {
		t.Fatalf("bad envelope: %+v", envelope)
	}
	key, err := envelopeKey(token)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := base64.RawURLEncoding.DecodeString(envelope.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := base64.RawURLEncoding.DecodeString(envelope.Data)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := gcm.Open(nil, nonce, sealed, []byte("mpx-provision-envelope-v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(plain, out); err != nil {
		t.Fatal(err)
	}
	return envelope
}

func TestValidatePublicBase(t *testing.T) {
	for _, good := range []string{"", "https://config.example.test", "http://127.0.0.1:8088", "http://localhost:8088"} {
		if err := validatePublicBase(good); err != nil {
			t.Fatalf("%q rejected: %v", good, err)
		}
	}
	for _, bad := range []string{"http://config.example.test", "https://user:pass@config.example.test", "https://config.example.test/#fragment", "https://config.example.test/?tenant=1", "https://config.example.test?tenant=1", "https://config.example.test?"} {
		if err := validatePublicBase(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func adminJSON(t *testing.T, client *http.Client, method, rawURL string, body any) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "secret")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestAdminSystemInfo(t *testing.T) {
	a := &app{adminUser: "admin", adminPass: "secret"}
	srv := httptest.NewServer(a.handler())
	defer srv.Close()
	resp := adminJSON(t, srv.Client(), http.MethodGet, srv.URL+"/admin/api/system", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("system status=%d", resp.StatusCode)
	}
	var info systemInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.Component != "mpx-provision" || info.Version == "" || info.APISchema != 2 {
		t.Fatalf("bad system info: %+v", info)
	}
}

func TestAdminUIContainsRedesignedNavigationAndRelayCopy(t *testing.T) {
	data, err := webFS.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(data)
	for _, want := range []string{"隧道同步地址", "落地同步地址", "出口同步地址", "currentAdminPassword", "一次性配对码", "同步配置", "更新到最新版", "deviceHealthSummary"} {
		if !strings.Contains(html, want) {
			t.Fatalf("admin UI missing %q", want)
		}
	}
}

func adminRequestWithPassword(t *testing.T, client *http.Client, method, rawURL, password string, body any) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestAdminPasswordChangePersistsAndInvalidatesOldCredentials(t *testing.T) {
	dir := t.TempDir()
	oldPass := "oldpass8"
	newPass := "newpass8"
	passwordFile := filepath.Join(dir, "admin-password")
	a := &app{adminUser: "admin", adminPass: oldPass, passwordFile: passwordFile}
	srv := httptest.NewServer(a.handler())
	defer srv.Close()

	wrong := adminRequestWithPassword(t, srv.Client(), http.MethodPost, srv.URL+"/admin/api/password", oldPass, passwordInput{CurrentPassword: "not-the-current-password", NewPassword: newPass})
	if wrong.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong-current status=%d", wrong.StatusCode)
	}
	_ = wrong.Body.Close()

	short := adminRequestWithPassword(t, srv.Client(), http.MethodPost, srv.URL+"/admin/api/password", oldPass, passwordInput{CurrentPassword: oldPass, NewPassword: "short7!"})
	if short.StatusCode != http.StatusBadRequest {
		t.Fatalf("short-password status=%d", short.StatusCode)
	}
	_ = short.Body.Close()

	changed := adminRequestWithPassword(t, srv.Client(), http.MethodPost, srv.URL+"/admin/api/password", oldPass, passwordInput{CurrentPassword: oldPass, NewPassword: newPass})
	if changed.StatusCode != http.StatusNoContent {
		data, _ := io.ReadAll(changed.Body)
		t.Fatalf("change status=%d body=%s", changed.StatusCode, data)
	}
	_ = changed.Body.Close()

	oldAuth := adminRequestWithPassword(t, srv.Client(), http.MethodGet, srv.URL+"/admin/api/system", oldPass, nil)
	if oldAuth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old password still valid: %d", oldAuth.StatusCode)
	}
	_ = oldAuth.Body.Close()
	newAuth := adminRequestWithPassword(t, srv.Client(), http.MethodGet, srv.URL+"/admin/api/system", newPass, nil)
	if newAuth.StatusCode != http.StatusOK {
		t.Fatalf("new password rejected: %d", newAuth.StatusCode)
	}
	_ = newAuth.Body.Close()

	data, err := os.ReadFile(passwordFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != newPass+"\n" {
		t.Fatal("persisted password content mismatch")
	}
	info, err := os.Stat(passwordFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("password file mode=%#o", got)
	}

	// A restart must prefer the persisted password over the bootstrap env value.
	reloaded, err := loadAdminPassword(passwordFile, oldPass)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded != newPass {
		t.Fatal("restart did not retain changed password")
	}
}

func TestAdminPasswordFilePermissionsAreTightened(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin-password")
	password := "persist8"
	if err := os.WriteFile(path, []byte(password+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := loadAdminPassword(path, "bootstrp")
	if err != nil {
		t.Fatal(err)
	}
	if got != password {
		t.Fatalf("password=%q", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%#o", info.Mode().Perm())
	}
}

func TestAdminPasswordValidation(t *testing.T) {
	for _, bad := range []string{"", "short", strings.Repeat("x", 7), strings.Repeat("x", 513), strings.Repeat("x", 24) + "\n"} {
		if err := validAdminPassword(bad); err == nil {
			t.Fatalf("accepted invalid password len=%d", len(bad))
		}
	}
	if err := validAdminPassword("valid123"); err != nil {
		t.Fatal(err)
	}
}

func TestEncryptedEnvelopeHidesSensitiveFieldsAndRejectsWrongSecret(t *testing.T) {
	payload := clientPayload{SchemaVersion: 4, Kind: "tunnel", Tunnel: &clientTunnel{tunnelPart: tunnelPart{TransportKey: strings.Repeat("c", 64), Relays: []relay{{Host: "203.0.113.7", Port: 8849}, {Host: "203.0.113.8", Port: 8849}}}}}
	token := strings.Repeat("ab", 32)
	envelope, err := encryptEnvelope(token, payload)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"203.0.113.7", "8849", strings.Repeat("c", 64), "transport_key", "relays"} {
		if bytes.Contains(wire, []byte(secret)) {
			t.Fatalf("encrypted wire exposed %q: %s", secret, wire)
		}
	}
	key, _ := envelopeKey(strings.Repeat("cd", 32))
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	nonce, _ := base64.RawURLEncoding.DecodeString(envelope.Nonce)
	sealed, _ := base64.RawURLEncoding.DecodeString(envelope.Data)
	if _, err := gcm.Open(nil, nonce, sealed, []byte("mpx-provision-envelope-v1")); err == nil {
		t.Fatal("wrong secret decrypted envelope")
	}
}

func TestEncryptedEnvelopeUsesFreshNonce(t *testing.T) {
	token := strings.Repeat("ef", 32)
	payload := map[string]any{"schema_version": 1, "value": "same"}
	a, err := encryptEnvelope(token, payload)
	if err != nil {
		t.Fatal(err)
	}
	b, err := encryptEnvelope(token, payload)
	if err != nil {
		t.Fatal(err)
	}
	if a.Nonce == b.Nonce || a.Data == b.Data {
		t.Fatal("encryption reused nonce/ciphertext")
	}
}
