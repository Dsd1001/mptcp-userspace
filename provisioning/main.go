package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var webFS embed.FS

var (
	Version  = "dev"
	SourceID = "unbound"
)

var apiAliasPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type relay struct {
	Host         string   `json:"host"`
	Port         int      `json:"port"`
	DownloadMbps *float64 `json:"download_mbps,omitempty"`
	UploadMbps   *float64 `json:"upload_mbps,omitempty"`
}

type encryptedEnvelope struct {
	Version int    `json:"v"`
	Nonce   string `json:"n"`
	Data    string `json:"d"`
}

type systemInfo struct {
	Component      string `json:"component"`
	Version        string `json:"version"`
	SourceID       string `json:"source_id"`
	APISchema      int    `json:"api_schema"`
	PasswordChange bool   `json:"password_change"`
}

type passwordInput struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func normalizeAPIAlias(raw string) (string, error) {
	alias := strings.ToLower(strings.TrimSpace(raw))
	if alias == "" {
		return "", nil
	}
	if !apiAliasPattern.MatchString(alias) {
		return "", errors.New("api_alias must be 1-64 lowercase letters, digits, hyphen or underscore and start with a letter or digit")
	}
	return alias, nil
}

func validMbps(v *float64) bool {
	if v == nil {
		return true
	}
	if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0.1 || *v > 6553.5 {
		return false
	}
	return math.Abs(math.Round(*v*10)-*v*10) < 0.000001
}

type app struct {
	tunnels      *tunnelStore
	devices      *deviceStore
	mutationMu   sync.Mutex
	adminUser    string
	authMu       sync.RWMutex
	adminPass    string
	passwordFile string
	publicBase   string
}

func validAdminPassword(pass string) error {
	if len(pass) < 8 {
		return errors.New("password must be at least 8 characters")
	}
	if len(pass) > 512 {
		return errors.New("password must be at most 512 characters")
	}
	if strings.ContainsAny(pass, "\x00\r\n") {
		return errors.New("password must not contain NUL or line breaks")
	}
	return nil
}

func loadAdminPassword(path, fallback string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := validAdminPassword(fallback); err != nil {
			return "", err
		}
		return fallback, nil
	}
	if err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("secure admin password file permissions: %w", err)
	}
	pass := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if err := validAdminPassword(pass); err != nil {
		return "", fmt.Errorf("invalid admin password file: %w", err)
	}
	return pass, nil
}

func writeAdminPassword(path, pass string) error {
	if err := validAdminPassword(pass); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(pass+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Chmod(path, 0o600)
}

func (a *app) passwordMatches(pass string) bool {
	a.authMu.RLock()
	defer a.authMu.RUnlock()
	return subtle.ConstantTimeCompare([]byte(pass), []byte(a.adminPass)) == 1
}

func (a *app) authOK(r *http.Request) bool {
	user, pass, ok := r.BasicAuth()
	if !ok {
		return false
	}
	a.authMu.RLock()
	defer a.authMu.RUnlock()
	return subtle.ConstantTimeCompare([]byte(user), []byte(a.adminUser)) == 1 && subtle.ConstantTimeCompare([]byte(pass), []byte(a.adminPass)) == 1
}

func (a *app) changePassword(current, next string) error {
	if err := validAdminPassword(next); err != nil {
		return err
	}
	a.authMu.Lock()
	defer a.authMu.Unlock()
	if subtle.ConstantTimeCompare([]byte(current), []byte(a.adminPass)) != 1 {
		return errors.New("current password is incorrect")
	}
	if subtle.ConstantTimeCompare([]byte(next), []byte(a.adminPass)) == 1 {
		return errors.New("new password must be different")
	}
	if a.passwordFile == "" {
		return errors.New("password persistence is not configured")
	}
	if err := writeAdminPassword(a.passwordFile, next); err != nil {
		return fmt.Errorf("persist admin password: %w", err)
	}
	a.adminPass = next
	return nil
}

func (a *app) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.authOK(r) {
			w.Header().Set("WWW-Authenticate", `Basic realm="MPX Provisioning"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (a *app) baseURL(r *http.Request) string {
	if a.publicBase != "" {
		return strings.TrimRight(a.publicBase, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func envelopeKey(token string) ([]byte, error) {
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("invalid provisioning token")
	}
	mac := hmac.New(sha256.New, raw)
	_, _ = mac.Write([]byte("mpx-provision-config-envelope-v1"))
	return mac.Sum(nil), nil
}

func encryptEnvelope(token string, v any) (encryptedEnvelope, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return encryptedEnvelope{}, err
	}
	key, err := envelopeKey(token)
	if err != nil {
		return encryptedEnvelope{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return encryptedEnvelope{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return encryptedEnvelope{}, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return encryptedEnvelope{}, err
	}
	sealed := gcm.Seal(nil, nonce, plain, []byte("mpx-provision-envelope-v1"))
	return encryptedEnvelope{Version: 1, Nonce: base64.RawURLEncoding.EncodeToString(nonce), Data: base64.RawURLEncoding.EncodeToString(sealed)}, nil
}

func writeEncryptedJSON(w http.ResponseWriter, status int, token string, v any) error {
	envelope, err := encryptEnvelope(token, v)
	if err != nil {
		return err
	}
	writeJSON(w, status, envelope)
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(r *http.Request, v any) error {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		return errors.New("Content-Type must be application/json")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 128<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("request must contain one JSON object")
	}
	return nil
}

func (a *app) adminPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	data, err := webFS.ReadFile("web/index.html")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	_, _ = w.Write(data)
}

func (a *app) adminSystem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, systemInfo{Component: "mpx-provision", Version: Version, SourceID: SourceID, APISchema: 2, PasswordChange: a.passwordFile != ""})
}

func (a *app) adminPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var in passwordInput
	if err := decodeJSON(r, &in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !a.passwordMatches(in.CurrentPassword) {
		http.Error(w, "current password is incorrect", http.StatusForbidden)
		return
	}
	if err := a.changePassword(in.CurrentPassword, in.NewPassword); err != nil {
		if strings.Contains(err.Error(), "current password") {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", 405)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, "ok\n")
	})
	for _, doc := range []string{docTunnel, docLanding, docExit} {
		mux.HandleFunc("/v1/"+doc+"/", a.publicTunnel(doc))
	}
	mux.HandleFunc("/v1/device/pair", a.devicePair)
	mux.HandleFunc("/v1/device/poll", a.devicePoll)
	mux.HandleFunc("/v1/device/report", a.deviceReport)
	mux.HandleFunc("/v1/device/unpair", a.deviceUnpair)
	mux.HandleFunc("/admin", a.requireAdmin(a.adminPage))
	mux.HandleFunc("/admin/", a.requireAdmin(a.adminPage))
	mux.HandleFunc("/admin/api/system", a.requireAdmin(a.adminSystem))
	mux.HandleFunc("/admin/api/password", a.requireAdmin(a.adminPassword))
	mux.HandleFunc("/admin/api/tunnels", a.requireAdmin(a.adminTunnels))
	mux.HandleFunc("/admin/api/tunnels/", a.requireAdmin(a.adminTunnelByID))
	mux.HandleFunc("/admin/api/devices", a.requireAdmin(a.adminDevices))
	mux.HandleFunc("/admin/api/devices/", a.requireAdmin(a.adminDeviceByID))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		mux.ServeHTTP(w, r)
	})
}

func validatePublicBase(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery {
		return errors.New("MPX_PROVISION_PUBLIC_BASE_URL must be an absolute URL without userinfo, query or fragment")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return errors.New("MPX_PROVISION_PUBLIC_BASE_URL must use HTTPS except for loopback development")
	}
	return nil
}

func getenv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func main() {
	listen := getenv("MPX_PROVISION_LISTEN", "127.0.0.1:8088")
	user := getenv("MPX_PROVISION_ADMIN_USER", "admin")
	bootstrapPass := os.Getenv("MPX_PROVISION_ADMIN_PASSWORD")
	publicBase := strings.TrimRight(strings.TrimSpace(os.Getenv("MPX_PROVISION_PUBLIC_BASE_URL")), "/")
	if err := validatePublicBase(publicBase); err != nil {
		log.Fatal(err)
	}
	dataDir := getenv("MPX_PROVISION_DATA_DIR", "./provisioning-data")
	passwordFile := getenv("MPX_PROVISION_ADMIN_PASSWORD_FILE", filepath.Join(dataDir, "admin-password"))
	pass, err := loadAdminPassword(passwordFile, bootstrapPass)
	if err != nil {
		log.Fatal(err)
	}
	ts, err := newTunnelStore(filepath.Join(dataDir, "tunnels.json"))
	if err != nil {
		log.Fatal(err)
	}
	ds, err := newDeviceStore(filepath.Join(dataDir, "devices.json"))
	if err != nil {
		log.Fatal(err)
	}
	a := &app{tunnels: ts, devices: ds, adminUser: user, adminPass: pass, passwordFile: passwordFile, publicBase: publicBase}
	srv := &http.Server{Addr: listen, Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	log.Printf("MPX Provisioning %s (%s) listening on %s (admin /admin)", Version, SourceID, listen)
	log.Fatal(srv.ListenAndServe())
}
