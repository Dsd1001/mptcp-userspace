// Package provisiontest is a minimal Provisioning server for tests.
package provisiontest

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type Server struct {
	*httptest.Server
	URL   string
	token string
	mu    sync.Mutex
	doc   any
}

func (s *Server) Set(doc any) { s.mu.Lock(); s.doc = doc; s.mu.Unlock() }

// New serves an encrypted document; a nil document answers 503.
func New(t testing.TB) *Server {
	raw := make([]byte, 32)
	rand.Read(raw)
	s := &Server{token: hex.EncodeToString(raw)}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		doc := s.doc
		s.mu.Unlock()
		if doc == nil || r.URL.Path != "/v1/test/"+s.token {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		plain, _ := json.Marshal(doc)
		mac := hmac.New(sha256.New, raw)
		mac.Write([]byte("mpx-provision-config-envelope-v1"))
		block, _ := aes.NewCipher(mac.Sum(nil))
		gcm, _ := cipher.NewGCM(block)
		nonce := make([]byte, gcm.NonceSize())
		rand.Read(nonce)
		sealed := gcm.Seal(nil, nonce, plain, []byte("mpx-provision-envelope-v1"))
		json.NewEncoder(w).Encode(map[string]any{"v": 1, "n": base64.RawURLEncoding.EncodeToString(nonce), "d": base64.RawURLEncoding.EncodeToString(sealed)})
	}))
	s.URL = s.Server.URL + "/v1/test/" + s.token
	t.Cleanup(s.Close)
	return s
}
