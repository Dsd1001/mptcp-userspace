// Package provision fetches configuration from an MPX Provisioning server.
package provision

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const MaxResponse = 256 << 10

// ValidateURL allows HTTPS, and plain HTTP only on this machine.
func ValidateURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("Provisioning URL 必须是没有 userinfo/fragment 的绝对 URL")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return nil, errors.New("远程 Provisioning URL 必须使用 HTTPS；HTTP 仅允许 localhost/loopback")
	}
	return u, nil
}

type envelope struct {
	Version int    `json:"v"`
	Nonce   string `json:"n"`
	Data    string `json:"d"`
}

func decrypt(data []byte, u *url.URL) ([]byte, error) {
	var e envelope
	if err := json.Unmarshal(data, &e); err != nil || e.Version == 0 || e.Nonce == "" || e.Data == "" {
		return nil, errors.New("Provisioning 响应没有加密封装")
	}
	if e.Version != 1 {
		return nil, errors.New("Provisioning 加密封装版本不受支持")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) == 0 {
		return nil, errors.New("Provisioning 加密响应缺少 API Secret")
	}
	token := parts[len(parts)-1]
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("Provisioning 加密响应需要有效的 API Secret")
	}
	mac := hmac.New(sha256.New, raw)
	_, _ = mac.Write([]byte("mpx-provision-config-envelope-v1"))
	key := mac.Sum(nil)
	nonce, err := base64.RawURLEncoding.DecodeString(e.Nonce)
	if err != nil {
		return nil, errors.New("Provisioning 加密 nonce 无效")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(e.Data)
	if err != nil {
		return nil, errors.New("Provisioning 加密 data 无效")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, sealed, []byte("mpx-provision-envelope-v1"))
	if err != nil {
		return nil, errors.New("Provisioning 配置解密失败")
	}
	return plain, nil
}

// Fetch returns the decrypted JSON document behind a synchronisation URL.
func Fetch(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := ValidateURL(rawURL)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("Provisioning API redirects are disabled")
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	resp, err := client.Do(req)
	if err != nil {
		// The URL holds the access secret: report the cause without it.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("Provisioning 无法连接：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Provisioning API HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*MaxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > 2*MaxResponse {
		return nil, errors.New("Provisioning API 响应为空或过大")
	}
	return decrypt(data, u)
}

// FetchTunnel fetches the two documents a client needs and joins them into one
// configuration. They must describe the same tunnel, because the landings are
// routes of its exit.
func FetchTunnel(ctx context.Context, tunnelURL, landingURL string) ([]byte, error) {
	type document struct {
		SchemaVersion int             `json:"schema_version"`
		Kind          string          `json:"kind"`
		ID            string          `json:"id"`
		Name          string          `json:"name"`
		Tunnel        json.RawMessage `json:"tunnel,omitempty"`
		Landings      json.RawMessage `json:"landings,omitempty"`
	}
	get := func(label, kind, rawURL string) (d document, err error) {
		data, err := Fetch(ctx, rawURL)
		if err == nil {
			err = json.Unmarshal(data, &d)
		}
		if err == nil && d.Kind != kind {
			err = errors.New("这个地址提供的不是所需的配置，请检查两个地址是否填反")
		}
		if err != nil {
			err = fmt.Errorf("%s同步地址：%w", label, err)
		}
		return d, err
	}
	c, err := get("隧道", "tunnel", tunnelURL)
	if err != nil {
		return nil, err
	}
	l, err := get("落地", "landings", landingURL)
	if err != nil {
		return nil, err
	}
	if c.ID != l.ID || c.SchemaVersion != l.SchemaVersion {
		return nil, errors.New("隧道和落地的同步地址不属于同一条隧道")
	}
	c.Landings = l.Landings
	return json.Marshal(c)
}
