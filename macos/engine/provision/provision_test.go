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

func TestFetchTunnel(t *testing.T) {
	a, b := provisiontest.New(t), provisiontest.New(t)
	ctx := context.Background()
	tunnel := map[string]any{"schema_version": 4, "kind": "tunnel", "id": "x", "name": "n", "tunnel": map[string]int{"r": 1}}
	landings := map[string]any{"schema_version": 4, "kind": "landings", "id": "x", "name": "n", "landings": map[string]int{"l": 2}}
	a.Set(tunnel)
	b.Set(landings)
	got, err := provision.FetchTunnel(ctx, a.URL, b.URL)
	if err != nil || string(got) != `{"schema_version":4,"kind":"tunnel","id":"x","name":"n","tunnel":{"r":1},"landings":{"l":2}}` {
		t.Fatalf("%s %v", got, err)
	}
	if _, err = provision.FetchTunnel(ctx, b.URL, a.URL); err == nil {
		t.Fatal("swapped URLs accepted")
	}
	landings["id"] = "y"
	b.Set(landings)
	if _, err = provision.FetchTunnel(ctx, a.URL, b.URL); err == nil {
		t.Fatal("two different tunnels accepted")
	}
	b.Set(nil)
	if _, err = provision.FetchTunnel(ctx, a.URL, b.URL); err == nil {
		t.Fatal("missing landings accepted")
	}
}
