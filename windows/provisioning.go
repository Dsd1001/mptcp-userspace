package main

import (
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
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maximumManagedResponseBytes = 512 * 1024

type encryptedEnvelope struct {
	V int    `json:"v"`
	N string `json:"n"`
	D string `json:"d"`
}

func validateProvisioningURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("请输入 Provisioning API URL")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return nil, errors.New("请输入有效的 Provisioning API URL")
	}
	if parsed.User != nil || parsed.Fragment != "" {
		return nil, errors.New("Provisioning URL 不能包含账号密码或 fragment")
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && loopback) {
		return nil, errors.New("Provisioning API 必须使用 HTTPS；仅 localhost 调试允许 HTTP")
	}
	parsed.Scheme = scheme
	return parsed, nil
}

func base64URLDecode(value string) ([]byte, error) {
	if m := len(value) % 4; m != 0 {
		value += strings.Repeat("=", 4-m)
	}
	return base64.URLEncoding.DecodeString(value)
}

func decryptManagedEnvelope(data []byte, endpoint *url.URL) ([]byte, error) {
	var env encryptedEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.V == 0 || env.N == "" || env.D == "" {
		return nil, errors.New("Provisioning 响应没有加密封装")
	}
	if env.V != 1 {
		return nil, errors.New("Provisioning 加密封装版本不受支持")
	}
	parts := strings.Split(strings.Trim(endpoint.Path, "/"), "/")
	if len(parts) == 0 {
		return nil, errors.New("Provisioning 加密响应需要有效的 API Secret")
	}
	token := parts[len(parts)-1]
	tokenData, err := hex.DecodeString(token)
	if err != nil || len(tokenData) != 32 {
		return nil, errors.New("Provisioning 加密响应需要有效的 API Secret")
	}
	nonce, err := base64URLDecode(env.N)
	if err != nil || len(nonce) != 12 {
		return nil, errors.New("Provisioning 加密响应 nonce 无效")
	}
	sealed, err := base64URLDecode(env.D)
	if err != nil || len(sealed) < 16 {
		return nil, errors.New("Provisioning 加密响应密文无效")
	}

	mac := hmac.New(sha256.New, tokenData)
	_, _ = mac.Write([]byte("mpx-provision-config-envelope-v1"))
	key := mac.Sum(nil)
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

// provisioningURLs are the two addresses a device synchronises from.
type provisioningURLs struct {
	Tunnel  string `json:"tunnel_url"`
	Landing string `json:"landing_url"`
}

// parseProvisioningURLs reads the stored form; anything else counts as none.
func parseProvisioningURLs(stored string) provisioningURLs {
	var u provisioningURLs
	if json.Unmarshal([]byte(stored), &u) != nil || u.Tunnel == "" || u.Landing == "" {
		return provisioningURLs{}
	}
	return u
}

// fetchTunnel joins the two documents. They must describe the same tunnel,
// because the landings are routes of its exit.
func fetchTunnel(u provisioningURLs) (tunnelConfig, error) {
	c, err := fetchDocument("隧道", "tunnel", u.Tunnel)
	if err != nil {
		return c, err
	}
	l, err := fetchDocument("落地", "landings", u.Landing)
	if err != nil {
		return c, err
	}
	if c.ID != l.ID {
		return c, errors.New("隧道和落地的同步地址不属于同一条隧道")
	}
	c.Landings = l.Landings
	return c, nil
}

func fetchDocument(label, kind, endpoint string) (tunnelConfig, error) {
	c, err := fetchEndpoint(kind, endpoint)
	if err != nil {
		err = fmt.Errorf("%s同步地址：%w", label, err)
	}
	return c, err
}

func fetchEndpoint(kind, endpointRaw string) (tunnelConfig, error) {
	var none tunnelConfig
	endpoint, err := validateProvisioningURL(endpointRaw)
	if err != nil {
		return none, err
	}
	req, err := http.NewRequest(http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return none, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "MPTCP-Desk-Windows/provisioning")
	client := &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL is a secret
		}
		return none, fmt.Errorf("Provisioning 无法连接: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return none, fmt.Errorf("Provisioning API HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maximumManagedResponseBytes+1))
	if err != nil {
		return none, err
	}
	if len(raw) == 0 || len(raw) > maximumManagedResponseBytes {
		return none, errors.New("Provisioning API 响应为空或超过 512 KiB")
	}
	payload, err := decryptManagedEnvelope(raw, endpoint)
	if err != nil {
		return none, err
	}
	if len(payload) == 0 || len(payload) > maximumManagedResponseBytes {
		return none, errors.New("Provisioning 解密配置为空或超过 512 KiB")
	}

	return parseDocument(payload, kind)
}

func displayProvisioningEndpoint(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "已配置"
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 {
		last := parts[len(parts)-1]
		if len(last) == 64 {
			if _, err := hex.DecodeString(last); err == nil {
				parts[len(parts)-1] = "••••••••"
			}
		}
	}
	u.Path = "/" + strings.Join(parts, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
