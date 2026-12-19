package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/go-routeros/routeros/v3"
	"github.com/go-routeros/routeros/v3/proto"
)

func TestRequestUserIP(t *testing.T) {
	tests := []struct {
		name           string
		remoteAddr     string
		xForwardedFor  string
		trustedProxies []string
		expected       string
	}{
		{
			name:          "Basic RemoteAddr",
			remoteAddr:    "192.168.1.100:12345",
			xForwardedFor: "",
			expected:      "192.168.1.100",
		},
		{
			name:          "IPv6 RemoteAddr",
			remoteAddr:    "[2001:db8::1]:8080",
			xForwardedFor: "",
			expected:      "2001:db8::1",
		},
		{
			name:          "Missing Port in RemoteAddr",
			remoteAddr:    "10.0.0.5",
			xForwardedFor: "",
			expected:      "10.0.0.5", // net.SplitHostPort fails, returns full string
		},
		{
			name:           "Single X-Forwarded-For Trusted",
			remoteAddr:     "127.0.0.1:54321",
			xForwardedFor:  "172.16.0.10",
			trustedProxies: []string{"127.0.0.1"},
			expected:       "172.16.0.10",
		},
		{
			name:           "Single X-Forwarded-For Untrusted",
			remoteAddr:     "127.0.0.1:54321",
			xForwardedFor:  "172.16.0.10",
			trustedProxies: []string{"192.168.1.1"},
			expected:       "127.0.0.1",
		},
		{
			name:           "Multiple X-Forwarded-For",
			remoteAddr:     "127.0.0.1:54321",
			xForwardedFor:  "203.0.113.5, 198.51.100.10",
			trustedProxies: []string{"127.0.0.1"},
			expected:       "198.51.100.10",
		},
		{
			name:           "Whitespace in X-Forwarded-For",
			remoteAddr:     "127.0.0.1:54321",
			xForwardedFor:  "  10.10.10.10  , 192.168.1.1",
			trustedProxies: []string{"127.0.0.1"},
			expected:       "192.168.1.1",
		},
		{
			name:           "Spoofed leftmost value is ignored",
			remoteAddr:     "127.0.0.1:54321",
			xForwardedFor:  "1.2.3.4, 192.168.99.50",
			trustedProxies: []string{"127.0.0.1"},
			expected:       "192.168.99.50",
		},
		{
			name:           "Trusted proxies in the chain are skipped",
			remoteAddr:     "127.0.0.1:54321",
			xForwardedFor:  "1.2.3.4, 192.168.99.50, 127.0.0.1",
			trustedProxies: []string{"127.0.0.1"},
			expected:       "192.168.99.50",
		},
		{
			name:           "Invalid X-Forwarded-For falls back to remote addr",
			remoteAddr:     "127.0.0.1:54321",
			xForwardedFor:  "not-an-ip",
			trustedProxies: []string{"127.0.0.1"},
			expected:       "127.0.0.1",
		},
		{
			name:           "CIDR trusted proxy",
			remoteAddr:     "192.168.1.20:54321",
			xForwardedFor:  "1.2.3.4, 10.0.0.5",
			trustedProxies: []string{"192.168.1.0/24"},
			expected:       "10.0.0.5",
		},
		{
			name:           "IPv4-mapped remote address matches IPv4 proxy",
			remoteAddr:     "[::ffff:127.0.0.1]:54321",
			xForwardedFor:  "1.2.3.4, 192.168.99.50",
			trustedProxies: []string{"127.0.0.1"},
			expected:       "192.168.99.50",
		},
		{
			name:           "IPv4-mapped remote address is normalized without XFF",
			remoteAddr:     "[::ffff:192.168.1.20]:54321",
			xForwardedFor:  "",
			trustedProxies: []string{},
			expected:       "192.168.1.20",
		},
		{
			name:           "IPv6 CIDR trusted proxy",
			remoteAddr:     "[fd00::10]:54321",
			xForwardedFor:  "2001:db8::5",
			trustedProxies: []string{"fd00::/8"},
			expected:       "2001:db8::5",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefixes, err := parseTrustedProxies(tt.trustedProxies)
			if err != nil {
				t.Fatalf("parseTrustedProxies() error: %v", err)
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remoteAddr
			if tt.xForwardedFor != "" {
				req.Header.Set("X-Forwarded-For", tt.xForwardedFor)
			}

			ip := requestUserIP(req, prefixes)
			if ip != tt.expected {
				t.Errorf("requestUserIP() = %v, want %v", ip, tt.expected)
			}
		})
	}
}

func TestParseTrustedProxies(t *testing.T) {
	prefixes, err := parseTrustedProxies([]string{"127.0.0.1", "192.168.1.0/24", "fd00::/8", " 10.0.0.5/8 "})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"127.0.0.1/32", "192.168.1.0/24", "fd00::/8", "10.0.0.0/8"}
	if len(prefixes) != len(want) {
		t.Fatalf("got %d prefixes, want %d", len(prefixes), len(want))
	}
	for i, p := range prefixes {
		if p.String() != want[i] {
			t.Errorf("prefix %d = %s, want %s", i, p, want[i])
		}
	}

	if _, err := parseTrustedProxies([]string{"not-an-ip"}); err == nil {
		t.Error("expected error for invalid trusted proxy entry")
	}
}

func TestCacheManagerGetIPInfo(t *testing.T) {
	// Create a standalone cache manager without a real router connection
	cache := &CacheManager{
		Leases: []map[string]string{
			{
				"address":            "192.168.88.50",
				"mac-address":        "00:11:22:33:44:55",
				"active-mac-address": "",
				".id":                "*A",
				"dynamic":            "false",
			},
			{
				"address":            "192.168.88.51",
				"mac-address":        "AA:BB:CC:DD:EE:FF",
				"active-mac-address": "AA:BB:CC:DD:EE:FF",
				".id":                "*B",
				"dynamic":            "true",
			},
		},
		BridgeHosts: map[string]string{
			"00:11:22:33:44:55": "ether1",
			"aa:bb:cc:dd:ee:ff": "wlan1",
		},
	}

	t.Run("Existing IP with normal MAC", func(t *testing.T) {
		lease, port, ok := cache.GetIPInfo("192.168.88.50")
		if !ok {
			t.Fatalf("Expected to find info for 192.168.88.50")
		}
		if lease[".id"] != "*A" {
			t.Errorf("Expected lease ID *A, got %s", lease[".id"])
		}
		if port != "ether1" {
			t.Errorf("Expected bridge port ether1, got %s", port)
		}
	})

	t.Run("Existing IP with active-mac-address", func(t *testing.T) {
		lease, port, ok := cache.GetIPInfo("192.168.88.51")
		if !ok {
			t.Fatalf("Expected to find info for 192.168.88.51")
		}
		if lease[".id"] != "*B" {
			t.Errorf("Expected lease ID *B, got %s", lease[".id"])
		}
		if port != "wlan1" {
			t.Errorf("Expected bridge port wlan1, got %s", port)
		}
	})

	t.Run("Non-existing IP", func(t *testing.T) {
		_, _, ok := cache.GetIPInfo("10.0.0.1")
		if ok {
			t.Errorf("Did not expect to find info for 10.0.0.1")
		}
	})
}

func TestHandleHealth(t *testing.T) {
	// Create dummy config and cache
	var config Config
	config.Server.Host = "127.0.0.1"
	config.Server.Port = 8080

	cache := &CacheManager{
		Connected: true,
		Health: map[string]string{
			"platform":          "MikroTik",
			"board-name":        "hAP ac2",
			"architecture-name": "arm",
			"version":           "7.12.1",
			"uptime":            "1d2h3m",
		},
	}

	handler := handleHealth(config, cache)

	t.Run("Valid GET Request", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		req.RemoteAddr = "192.168.88.250:54321" // Simulate a client IP
		rr := httptest.NewRecorder()

		handler.ServeHTTP(rr, req)

		if status := rr.Code; status != http.StatusOK {
			t.Errorf("handler returned wrong status code: got %v want %v", status, http.StatusOK)
		}

		var response map[string]any
		if err := json.NewDecoder(rr.Body).Decode(&response); err != nil {
			t.Fatalf("Failed to decode response JSON: %v", err)
		}

		if response["status"] != "ok" {
			t.Errorf("Expected status 'ok', got %v", response["status"])
		}

		if response["connected"] != true {
			t.Errorf("Expected connected true, got %v", response["connected"])
		}

		data, ok := response["data"].(map[string]any)
		if !ok {
			t.Fatalf("Expected data object in response")
		}

		if data["user-ip"] != "192.168.88.250" {
			t.Errorf("Expected user-ip 192.168.88.250, got %v", data["user-ip"])
		}

		info, ok := data["info"].(map[string]any)
		if !ok {
			t.Fatalf("Expected info object in data")
		}

		if info["board-name"] != "hAP ac2" {
			t.Errorf("Expected board-name 'hAP ac2', got %v", info["board-name"])
		}
	})

	t.Run("Invalid POST Request", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/health", nil)
		rr := httptest.NewRecorder()

		handler.ServeHTTP(rr, req)

		if status := rr.Code; status != http.StatusMethodNotAllowed {
			t.Errorf("handler returned wrong status code for POST: got %v want %v", status, http.StatusMethodNotAllowed)
		}
	})
}

func TestBuildTLSConfig(t *testing.T) {
	t.Run("Default verification", func(t *testing.T) {
		cfg, err := buildTLSConfig(Config{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.InsecureSkipVerify {
			t.Error("expected certificate verification to stay enabled")
		}
	})

	t.Run("Insecure opt-in", func(t *testing.T) {
		var c Config
		c.Router.InsecureTLS = true
		cfg, err := buildTLSConfig(c)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !cfg.InsecureSkipVerify || cfg.VerifyConnection != nil {
			t.Error("expected plain insecure config")
		}
	})

	t.Run("Missing caFile", func(t *testing.T) {
		var c Config
		c.Router.CAFile = filepath.Join(t.TempDir(), "missing.crt")
		if _, err := buildTLSConfig(c); err == nil {
			t.Error("expected error for missing caFile")
		}
	})

	t.Run("Invalid PEM", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bad.crt")
		if err := os.WriteFile(path, []byte("not a certificate"), 0o600); err != nil {
			t.Fatal(err)
		}
		var c Config
		c.Router.CAFile = path
		if _, err := buildTLSConfig(c); err == nil {
			t.Error("expected error for PEM without certificates")
		}
	})

	t.Run("CA file keeps verification", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer server.Close()

		path := filepath.Join(t.TempDir(), "ca.crt")
		pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
		if err := os.WriteFile(path, pemData, 0o600); err != nil {
			t.Fatal(err)
		}

		var c Config
		c.Router.CAFile = path
		cfg, err := buildTLSConfig(c)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.InsecureSkipVerify {
			t.Error("expected hostname verification to stay enabled with caFile")
		}
		if cfg.RootCAs == nil {
			t.Error("expected caFile to populate RootCAs")
		}
	})
}

func TestDialTimesOutOnSilentRouter(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()

	_, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	var config Config
	config.Router.Host = "127.0.0.1"
	config.Router.Port = port
	config.Router.Username = "admin"
	config.Router.Password = "x"
	config.dialTimeout = 300 * time.Millisecond

	start := time.Now()
	if _, err := dial(config); err == nil {
		t.Fatal("expected dial to fail against a router that never answers login")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("dial ignored the timeout, took %v", elapsed)
	}
}

func TestStartPollingDoesNotBlock(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	var config Config
	config.Router.Host = "127.0.0.1"
	config.Router.Port = port
	config.Router.Username = "admin"
	config.Router.Password = "x"
	config.dialTimeout = 200 * time.Millisecond

	router := NewRouterManager(config, slog.NewTextHandler(io.Discard, nil))
	cache := NewCacheManager(router)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()
	cache.StartPolling(ctx)
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("StartPolling blocked startup for %v", elapsed)
	}
}

func TestIsDeviceError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"trap keeps connection", &routeros.DeviceError{Sentence: &proto.Sentence{Word: "!trap"}}, true},
		{"fatal drops connection", &routeros.DeviceError{Sentence: &proto.Sentence{Word: "!fatal"}}, false},
		{"transport error drops connection", errors.New("i/o timeout"), false},
		{"wrapped trap keeps connection", fmt.Errorf("wrapped: %w", &routeros.DeviceError{Sentence: &proto.Sentence{Word: "!trap"}}), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isDeviceError(tt.err); got != tt.want {
				t.Errorf("isDeviceError() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHandleHealthDisconnected(t *testing.T) {
	cache := &CacheManager{Connected: false, Health: map[string]string{}}
	handler := handleHealth(Config{}, cache)

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rr.Code)
	}
	var response map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response["status"] != "error" {
		t.Errorf("Expected status 'error', got %v", response["status"])
	}
	if response["connected"] != false {
		t.Errorf("Expected connected false, got %v", response["connected"])
	}
}

func TestCacheClearedOnPollError(t *testing.T) {
	var routerConfig Config
	routerConfig.Router.Host = "127.0.0.1"
	routerConfig.Router.Port = 1

	cache := &CacheManager{
		router:        NewRouterManager(routerConfig, nil),
		Leases:        []map[string]string{{"address": "192.168.88.50"}},
		RoutingTables: []map[string]string{{"name": "main"}},
		RoutingRules:  []map[string]string{{"table": "main"}},
		BridgeHosts:   map[string]string{"aa:bb:cc:dd:ee:ff": "ether1"},
	}

	cache.updateLeases()
	cache.updateRouting()
	cache.updateBridgeHosts()

	if len(cache.Leases) != 0 {
		t.Errorf("expected stale leases to be cleared, got %v", cache.Leases)
	}
	if len(cache.RoutingTables) != 0 || len(cache.RoutingRules) != 0 {
		t.Errorf("expected stale routing data to be cleared, got tables=%v rules=%v", cache.RoutingTables, cache.RoutingRules)
	}
	if len(cache.BridgeHosts) != 0 {
		t.Errorf("expected stale bridge hosts to be cleared, got %v", cache.BridgeHosts)
	}
}

func TestLoadConfig(t *testing.T) {
	t.Run("missing file uses defaults", func(t *testing.T) {
		config, err := loadConfig(filepath.Join(t.TempDir(), "config.yaml"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if config.Server.Host != "0.0.0.0" || config.Server.Port != 8080 {
			t.Errorf("server defaults = %s:%d", config.Server.Host, config.Server.Port)
		}
		if config.Router.Host != "192.168.88.1" || config.Router.Port != 8728 {
			t.Errorf("router defaults = %s:%d", config.Router.Host, config.Router.Port)
		}
		if config.Router.Username != "admin" || config.Router.UseTLS {
			t.Errorf("router auth/tls defaults = %q useTLS=%v", config.Router.Username, config.Router.UseTLS)
		}
		if !config.Features.PortMapping {
			t.Error("portMapping should default to true")
		}
	})

	t.Run("file overrides only present fields", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		data := []byte("server:\n  port: 9000\nrouter:\n  host: 10.0.0.1\n  useTLS: true\nfeatures:\n  portMapping: false\n")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		config, err := loadConfig(path)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if config.Server.Host != "0.0.0.0" || config.Server.Port != 9000 {
			t.Errorf("server = %s:%d, want 0.0.0.0:9000", config.Server.Host, config.Server.Port)
		}
		if config.Router.Host != "10.0.0.1" || config.Router.Port != 8728 || config.Router.Username != "admin" {
			t.Errorf("router = %s:%d %q, want 10.0.0.1:8728 admin", config.Router.Host, config.Router.Port, config.Router.Username)
		}
		if !config.Router.UseTLS {
			t.Error("useTLS should be true")
		}
		if config.Features.PortMapping {
			t.Error("portMapping should be false")
		}
	})

	t.Run("invalid yaml returns error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("server: [\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadConfig(path); err == nil {
			t.Error("expected parse error")
		}
	})
}
