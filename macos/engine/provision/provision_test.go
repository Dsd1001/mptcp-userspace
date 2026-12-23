package provision_test

import (
	"context"
	"strings"
	"testing"

	"mptcp-desktop/engine/provision"
	"mptcp-desktop/engine/provision/provisiontest"
)

func TestFetch(t *testing.T) {
	s := provisiontest.New(t)
	s.Set(map[string]int{"a": 1})
	got, err := provision.Fetch(context.Background(), s.URL)
	if err != nil || string(got) != `{"a":1}` {
		t.Fatalf("%s %v", got, err)
	}
	for _, bad := range []string{"http://example.com/v1/x", "https://u:p@example.com/x", "ftp://127.0.0.1/x", "", s.URL + "0"} {
		if _, err := provision.Fetch(context.Background(), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	secret := s.URL[strings.LastIndex(s.URL, "/")+1:]
	s.Close()
	if _, err := provision.Fetch(context.Background(), s.URL); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("offline error: %v", err)
	}
}
