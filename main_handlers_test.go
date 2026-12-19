package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-routeros/routeros/v3"
	"github.com/go-routeros/routeros/v3/proto"
)

type fakeRouter struct {
	calls *[][]string
	run   func(args []string) (*routeros.Reply, error)
}

func (f fakeRouter) RunArgs(args []string) (*routeros.Reply, error) {
	*f.calls = append(*f.calls, args)
	return f.run(args)
}

func replyWith(rows ...map[string]string) *routeros.Reply {
	r := &routeros.Reply{}
	for _, row := range rows {
		r.Re = append(r.Re, &proto.Sentence{Word: "!re", Map: row})
	}
	return r
}

func newTestServer(t *testing.T, run func(args []string) (*routeros.Reply, error)) (http.Handler, *[][]string) {
	t.Helper()
	calls := &[][]string{}
	var config Config
	config.Features.PortMapping = true
	// The handlers may refresh the cache in the background, so give it a router
	// that fails fast instead of nil.
	var routerConfig Config
	routerConfig.Router.Host = "127.0.0.1"
	routerConfig.Router.Port = 1
	cache := NewCacheManager(NewRouterManager(routerConfig, nil))
	return newMux(config, fakeRouter{calls: calls, run: run}, cache), calls
}

func doRequest(mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "192.168.88.50:1234"
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestPortMappingRejectsForeignRule(t *testing.T) {
	mux, _ := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		return replyWith(map[string]string{".id": "*1", "to-addresses": "10.0.0.1"}), nil
	})

	rr := doRequest(mux, http.MethodPut, "/api/port-mapping", `{".id":"*1","disabled":"true"}`)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403; body: %s", rr.Code, rr.Body.String())
	}
}

func TestPortMappingRejectsActivePortConflict(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		if args[0] == "/ip/firewall/nat/print" {
			return replyWith(map[string]string{"disabled": "false", "protocol": "tcp", "dst-port": "8080"}), nil
		}
		return &routeros.Reply{}, nil
	})

	rr := doRequest(mux, http.MethodPost, "/api/port-mapping", `{"protocol":"tcp","externalPort":"8080","internalPort":"80"}`)
	if rr.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409; body: %s", rr.Code, rr.Body.String())
	}
	for _, call := range *calls {
		if call[0] == "/ip/firewall/nat/add" {
			t.Fatal("rule was added despite the conflict")
		}
	}
}

func TestPortMappingAllowsDisabledPortReuse(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		if args[0] == "/ip/firewall/nat/print" {
			return replyWith(map[string]string{"disabled": "true", "protocol": "tcp", "dst-port": "8080"}), nil
		}
		return &routeros.Reply{}, nil
	})

	rr := doRequest(mux, http.MethodPost, "/api/port-mapping", `{"protocol":"tcp","externalPort":"8080","internalPort":"80"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	added := false
	for _, call := range *calls {
		if call[0] == "/ip/firewall/nat/add" {
			added = true
		}
	}
	if !added {
		t.Fatal("expected the rule to be added")
	}
}

func TestIPRuleRejectsForeignRule(t *testing.T) {
	mux, _ := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		return replyWith(map[string]string{".id": "*5", "src-address": "10.0.0.1/32"}), nil
	})

	rr := doRequest(mux, http.MethodPost, "/api/ip-rule", `{".id":"*5","table":"main"}`)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403; body: %s", rr.Code, rr.Body.String())
	}
}

func TestIPRuleUpdatesOwnRule(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		if args[0] == "/routing/rule/print" {
			return replyWith(map[string]string{".id": "*5", "src-address": "192.168.88.50/32", "action": "lookup"}), nil
		}
		return &routeros.Reply{}, nil
	})

	rr := doRequest(mux, http.MethodPost, "/api/ip-rule", `{".id":"*5","table":"main"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	updated := false
	for _, call := range *calls {
		if call[0] == "/routing/rule/set" {
			updated = true
		}
	}
	if !updated {
		t.Fatal("expected the rule to be updated")
	}
}

func TestPortMappingUpdatesStateAndCommentAtomically(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		if args[0] == "/ip/firewall/nat/print" {
			return replyWith(map[string]string{".id": "*1", "to-addresses": "192.168.88.50"}), nil
		}
		return &routeros.Reply{}, nil
	})

	rr := doRequest(mux, http.MethodPut, "/api/port-mapping", `{".id":"*1","disabled":"true","comment":" test "}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200; body: %s", rr.Code, rr.Body.String())
	}

	var sets [][]string
	for _, call := range *calls {
		if call[0] == "/ip/firewall/nat/set" {
			sets = append(sets, call)
		}
		if call[0] == "/ip/firewall/nat/enable" || call[0] == "/ip/firewall/nat/disable" {
			t.Fatalf("expected one atomic set, got separate command %s", call[0])
		}
	}
	if len(sets) != 1 {
		t.Fatalf("expected one set call, got %d", len(sets))
	}
	joined := strings.Join(sets[0], " ")
	if !strings.Contains(joined, "=disabled=yes") || !strings.Contains(joined, "=comment=test") {
		t.Fatalf("set call misses fields: %v", sets[0])
	}
}

func TestMutationRequiresJSONContentType(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		return &routeros.Reply{}, nil
	})

	tests := []struct {
		name        string
		method      string
		path        string
		body        string
		contentType string
	}{
		{"make static without type", http.MethodPost, "/api/dhcp-make-static", "", ""},
		{"port mapping with text/plain", http.MethodPost, "/api/port-mapping", `{"protocol":"tcp","externalPort":"8080","internalPort":"80"}`, "text/plain"},
		{"delete without type", http.MethodDelete, "/api/port-mapping", `{".id":"*1"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			req.RemoteAddr = "192.168.88.50:1234"
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, req)
			if rr.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("got %d, want 415; body: %s", rr.Code, rr.Body.String())
			}
		})
	}
	if len(*calls) != 0 {
		t.Errorf("router should not be called for rejected requests, got %d calls", len(*calls))
	}

	req := httptest.NewRequest(http.MethodPost, "/api/ip-rule", strings.NewReader(`{}`))
	req.RemoteAddr = "192.168.88.50:1234"
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code == http.StatusUnsupportedMediaType {
		t.Fatal("application/json with charset was rejected")
	}
}

func TestIPRuleGETSkipsDisabledAndNonLookupRules(t *testing.T) {
	var calls [][]string
	fr := fakeRouter{calls: &calls, run: func(args []string) (*routeros.Reply, error) {
		return &routeros.Reply{}, nil
	}}
	var config Config
	cache := NewCacheManager(NewRouterManager(Config{}, nil))
	cache.RoutingRules = []map[string]string{
		{".id": "*1", "src-address": "192.168.88.50/32", "action": "lookup", "disabled": "true", "table": "vpn_wg0"},
		{".id": "*2", "src-address": "192.168.88.50/32", "action": "lookup-only-in-table", "table": "vpn_wg0"},
		{".id": "*3", "src-address": "192.168.88.50/32", "action": "lookup", "disabled": "false", "table": "main"},
	}
	handler := newMux(config, fr, cache)

	rr := doRequest(handler, http.MethodGet, "/api/ip-rule", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rr.Code)
	}
	var resp struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data[".id"] != "*3" || resp.Data["table"] != "main" {
		t.Fatalf("got rule %v, want active lookup rule *3/main", resp.Data)
	}
}

func TestIPRulePOSTRejectsDisabledOrNonLookupRule(t *testing.T) {
	tests := []struct {
		name string
		rule map[string]string
	}{
		{"disabled", map[string]string{".id": "*1", "src-address": "192.168.88.50/32", "action": "lookup", "disabled": "true"}},
		{"non-lookup", map[string]string{".id": "*2", "src-address": "192.168.88.50/32", "action": "lookup-only-in-table", "dst-address": "10.0.0.0/8"}},
		{"with dst", map[string]string{".id": "*3", "src-address": "192.168.88.50/32", "action": "lookup", "dst-address": "10.0.0.0/8"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls [][]string
			fr := fakeRouter{calls: &calls, run: func(args []string) (*routeros.Reply, error) {
				return replyWith(tt.rule), nil
			}}
			handler := newMux(Config{}, fr, NewCacheManager(NewRouterManager(Config{}, nil)))

			rr := doRequest(handler, http.MethodPost, "/api/ip-rule", `{".id":"*1","table":"main"}`)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("got %d, want 403; body: %s", rr.Code, rr.Body.String())
			}
			for _, call := range calls {
				if call[0] == "/routing/rule/set" {
					t.Fatal("rule must not be updated")
				}
			}
		})
	}
}

func TestPortMappingRejectsWhenConflictCheckFails(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		if args[0] == "/ip/firewall/nat/print" {
			return nil, errors.New("router query failed")
		}
		return &routeros.Reply{}, nil
	})

	rr := doRequest(mux, http.MethodPost, "/api/port-mapping", `{"protocol":"tcp","externalPort":"8080","internalPort":"80"}`)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("got %d, want 502; body: %s", rr.Code, rr.Body.String())
	}
	for _, call := range *calls {
		if call[0] == "/ip/firewall/nat/add" {
			t.Fatal("rule must not be added when the conflict check fails")
		}
	}
}

func TestPortMappingSerializesConcurrentAdds(t *testing.T) {
	var mu sync.Mutex
	added := false
	adds := 0
	mux, _ := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		switch args[0] {
		case "/ip/firewall/nat/print":
			if added {
				return replyWith(map[string]string{"disabled": "false"}), nil
			}
			return &routeros.Reply{}, nil
		case "/ip/firewall/nat/add":
			adds++
			added = true
			return &routeros.Reply{}, nil
		}
		return &routeros.Reply{}, nil
	})

	const workers = 2
	statuses := make(chan int, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := doRequest(mux, http.MethodPost, "/api/port-mapping", `{"protocol":"tcp","externalPort":"8080","internalPort":"80"}`)
			statuses <- rr.Code
		}()
	}
	wg.Wait()
	close(statuses)

	got := map[int]int{}
	for code := range statuses {
		got[code]++
	}
	if got[http.StatusOK] != 1 || got[http.StatusConflict] != 1 {
		t.Fatalf("got statuses %v, want one 200 and one 409", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if adds != 1 {
		t.Fatalf("adds = %d, want 1", adds)
	}
}

func TestUnknownAPIPathReturnsJSON404(t *testing.T) {
	mux, _ := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		return &routeros.Reply{}, nil
	})

	rr := doRequest(mux, http.MethodGet, "/api/ip-rul", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404; body: %s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body: %s", err, rr.Body.String())
	}
	if body["status"] != "error" {
		t.Errorf("status = %v, want error", body["status"])
	}

	health := doRequest(mux, http.MethodGet, "/api/health", "")
	if health.Code != http.StatusOK {
		t.Fatalf("health got %d, want 200", health.Code)
	}
}

func TestDHCPMakeStaticRejectsStaticLease(t *testing.T) {
	var calls [][]string
	fr := fakeRouter{calls: &calls, run: func(args []string) (*routeros.Reply, error) {
		return &routeros.Reply{}, nil
	}}
	cache := NewCacheManager(fr)
	cache.Leases = []map[string]string{{".id": "*1", "address": "192.168.88.50", "dynamic": "false"}}
	handler := newMux(Config{}, fr, cache)

	rr := doRequest(handler, http.MethodPost, "/api/dhcp-make-static", "")
	if rr.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409; body: %s", rr.Code, rr.Body.String())
	}
	for _, call := range calls {
		if call[0] == "/ip/dhcp-server/lease/make-static" {
			t.Fatal("static lease must not be made static again")
		}
	}
}

func TestDHCPMakeStaticSuccess(t *testing.T) {
	dynamic := "true"
	var calls [][]string
	fr := fakeRouter{calls: &calls, run: func(args []string) (*routeros.Reply, error) {
		switch args[0] {
		case "/ip/dhcp-server/lease/make-static":
			dynamic = "false"
			return &routeros.Reply{}, nil
		case "/ip/dhcp-server/lease/print":
			return replyWith(map[string]string{
				".id":      "*1",
				"address":  "192.168.88.50",
				"dynamic":  dynamic,
				"disabled": "false",
			}), nil
		}
		return &routeros.Reply{}, nil
	}}
	cache := NewCacheManager(fr)
	cache.Leases = []map[string]string{{".id": "*1", "address": "192.168.88.50", "dynamic": "true"}}
	handler := newMux(Config{}, fr, cache)

	rr := doRequest(handler, http.MethodPost, "/api/dhcp-make-static", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	madeStatic := false
	for _, call := range calls {
		if call[0] == "/ip/dhcp-server/lease/make-static" && call[1] == "=.id=*1" {
			madeStatic = true
		}
	}
	if !madeStatic {
		t.Fatal("expected make-static command for lease *1")
	}
}

func TestDHCPMakeStaticRouterError(t *testing.T) {
	fr := fakeRouter{calls: &[][]string{}, run: func(args []string) (*routeros.Reply, error) {
		return nil, errors.New("router rejected request")
	}}
	cache := NewCacheManager(fr)
	cache.Leases = []map[string]string{{".id": "*1", "address": "192.168.88.50", "dynamic": "true"}}
	handler := newMux(Config{}, fr, cache)

	rr := doRequest(handler, http.MethodPost, "/api/dhcp-make-static", "")
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("got %d, want 502; body: %s", rr.Code, rr.Body.String())
	}
}

func TestDHCPMakeStaticMissingLease(t *testing.T) {
	fr := fakeRouter{calls: &[][]string{}, run: func(args []string) (*routeros.Reply, error) {
		return &routeros.Reply{}, nil
	}}
	handler := newMux(Config{}, fr, NewCacheManager(fr))

	rr := doRequest(handler, http.MethodPost, "/api/dhcp-make-static", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404; body: %s", rr.Code, rr.Body.String())
	}
}

func TestPortMappingDeleteRejectsForeignRule(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		return replyWith(map[string]string{".id": "*1", "to-addresses": "10.0.0.1"}), nil
	})

	rr := doRequest(mux, http.MethodDelete, "/api/port-mapping", `{".id":"*1"}`)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403; body: %s", rr.Code, rr.Body.String())
	}
	for _, call := range *calls {
		if call[0] == "/ip/firewall/nat/remove" {
			t.Fatal("foreign rule must not be removed")
		}
	}
}

func TestPortMappingDeleteOwnRule(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		if args[0] == "/ip/firewall/nat/print" {
			return replyWith(map[string]string{".id": "*1", "to-addresses": "192.168.88.50"}), nil
		}
		return &routeros.Reply{}, nil
	})

	rr := doRequest(mux, http.MethodDelete, "/api/port-mapping", `{".id":"*1"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	removed := false
	for _, call := range *calls {
		if call[0] == "/ip/firewall/nat/remove" && call[1] == "=.id=*1" {
			removed = true
		}
	}
	if !removed {
		t.Fatal("expected remove command for own rule *1")
	}
}

func TestPortMappingEnableSetsDisabledNo(t *testing.T) {
	mux, calls := newTestServer(t, func(args []string) (*routeros.Reply, error) {
		if args[0] == "/ip/firewall/nat/print" {
			return replyWith(map[string]string{".id": "*1", "to-addresses": "192.168.88.50"}), nil
		}
		return &routeros.Reply{}, nil
	})

	rr := doRequest(mux, http.MethodPut, "/api/port-mapping", `{".id":"*1","disabled":"false"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	found := false
	for _, call := range *calls {
		if call[0] == "/ip/firewall/nat/set" && strings.Contains(strings.Join(call, " "), "=disabled=no") {
			found = true
		}
	}
	if !found {
		t.Fatal("expected set with =disabled=no")
	}
}
