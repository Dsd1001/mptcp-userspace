package main

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestTunnelConfigRoundTripAndRejections(t *testing.T) {
	c, err := defaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decodeConfig(configBytes(c)); err != nil || got.Routes[0] != c.Routes[0] {
		t.Fatalf("round trip: %+v %v", got.Routes, err)
	}
	for name, mutate := range map[string]func(*Config){
		"no routes":      func(c *Config) { c.Routes = nil },
		"duplicate":      func(c *Config) { c.Routes = append(c.Routes, c.Routes[0]) },
		"bad name":       func(c *Config) { c.Routes[0].Name = "HKT 1" },
		"bare host":      func(c *Config) { c.Routes[0].TCP = "example" },
		"unspecified":    func(c *Config) { c.Routes[0].TCP = "0.0.0.0:443" },
		"bad UDP":        func(c *Config) { c.Routes[0].UDP = "127.0.0.1" },
		"loop":           func(c *Config) { c.Routes[0].TCP = "127.0.0.1:24001" },
		"too many":       func(c *Config) { c.MaxSessions = 65 },
		"privileged":     func(c *Config) { c.Listen = "0.0.0.0:443" },
		"earlier schema": func(c *Config) { c.SchemaVersion = 1 },
	} {
		b := c
		b.Routes = append([]Route(nil), c.Routes...)
		mutate(&b)
		if _, err := decodeConfig(configBytes(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := decodeConfig([]byte(`{"schema_version":1,"listen_tcp":"0.0.0.0:8849"}`)); err == nil || !strings.Contains(err.Error(), "schema_version=2") {
		t.Fatalf("foreign config error=%v", err)
	}
}

func TestConfigureRoutes(t *testing.T) {
	c, err := defaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	input := "0.0.0.0:8849\n\nhkt hkt.example.com:8443\nhkbn 127.0.0.1:20000 127.0.0.1:20000\n-local\nbad\n\n\n\n\n"
	var out bytes.Buffer
	term := terminal{reader: bufio.NewReader(strings.NewReader(input)), out: &out}
	got, err := term.configure(c)
	if err != nil {
		t.Fatal(err)
	}
	if got.Listen != "0.0.0.0:8849" || len(got.Routes) != 2 || got.Routes[0] != (Route{Name: "hkt", TCP: "hkt.example.com:8443"}) || got.Routes[1].UDP != "127.0.0.1:20000" || got.TransportKey != c.TransportKey {
		t.Fatalf("configured %+v", got.Routes)
	}
}
