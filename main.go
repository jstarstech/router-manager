package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-routeros/routeros/v3"
	"github.com/spf13/viper"
)

type Config struct {
	Server struct {
		Port           int      `mapstructure:"port"`
		Host           string   `mapstructure:"host"`
		TrustedProxies []string `mapstructure:"trustedProxies"`
	} `mapstructure:"server"`
	Router struct {
		Host        string `mapstructure:"host"`
		Port        int    `mapstructure:"port"`
		Username    string `mapstructure:"username"`
		Password    string `mapstructure:"password"`
		UseTLS      bool   `mapstructure:"useTLS"`
		InsecureTLS bool   `mapstructure:"insecureTLS"`
		CAFile      string `mapstructure:"caFile"`
		Debug       bool   `mapstructure:"debug"`
	} `mapstructure:"router"`
	Features struct {
		PortMapping bool `mapstructure:"portMapping"`
	} `mapstructure:"features"`

	trustedProxies []netip.Prefix
	dialTimeout    time.Duration
}

const maxConcurrentCommands = 4

type RouterManager struct {
	config       Config
	client       *routeros.Client
	handler      slog.Handler
	mu           sync.Mutex
	commandSlots chan struct{}
}

func NewRouterManager(config Config, handler slog.Handler) *RouterManager {
	return &RouterManager{
		config:       config,
		handler:      handler,
		commandSlots: make(chan struct{}, maxConcurrentCommands),
	}
}

func (m *RouterManager) getClient() (*routeros.Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.client != nil {
		return m.client, nil
	}

	client, err := dial(m.config)
	if err != nil {
		return nil, err
	}

	client.SetLogHandler(m.handler)
	errChan := client.Async()
	m.client = client

	// Background listener for connection errors
	go func(c *routeros.Client, ec <-chan error) {
		for err := range ec {
			if err != nil {
				log.Printf("Router connection error: %v", err)
				m.mu.Lock()
				if m.client == c {
					m.client = nil
				}
				m.mu.Unlock()
				c.Close()
				break
			}
		}
	}(client, errChan)

	return m.client, nil
}

func (m *RouterManager) acquireCommandSlot(ctx context.Context) error {
	select {
	case m.commandSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("router busy: %w", ctx.Err())
	}
}

func (m *RouterManager) releaseCommandSlot() {
	<-m.commandSlots
}

func (m *RouterManager) RunArgs(args []string) (*routeros.Reply, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := m.acquireCommandSlot(ctx); err != nil {
		return nil, err
	}
	defer m.releaseCommandSlot()

	client, err := m.getClient()
	if err != nil {
		return nil, err
	}

	res, err := client.RunArgsContext(ctx, args)
	if err == nil {
		return res, nil
	}

	// A device-level rejection (!trap) leaves the connection healthy. Only
	// transport failures, and !fatal, mean the client may be stuck.
	if isDeviceError(err) {
		return nil, err
	}

	m.mu.Lock()
	if m.client == client {
		m.client = nil
	}
	m.mu.Unlock()
	client.Close()
	return nil, err
}

func isDeviceError(err error) bool {
	var deviceErr *routeros.DeviceError
	return errors.As(err, &deviceErr) && deviceErr.Sentence.Word != "!fatal"
}

type CacheManager struct {
	router routerRunner
	mu     sync.RWMutex

	Connected     bool
	Health        map[string]string
	Leases        []map[string]string
	RoutingTables []map[string]string
	RoutingRules  []map[string]string
	BridgeHosts   map[string]string // MAC -> Interface
}

func NewCacheManager(router routerRunner) *CacheManager {
	return &CacheManager{
		router:      router,
		Connected:   false,
		Health:      make(map[string]string),
		BridgeHosts: make(map[string]string),
	}
}

func (c *CacheManager) StartPolling(ctx context.Context) {
	// Fast poll for health/resources
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.updateHealth()
			}
		}
	}()

	// Medium poll for state
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.updateLeases()
				c.updateRouting()
				c.updateBridgeHosts()
			}
		}
	}()

	// Initial fetch, off the startup path so the HTTP server is reachable
	// even when the router is down.
	go func() {
		c.updateHealth()
		c.updateLeases()
		c.updateRouting()
		c.updateBridgeHosts()
	}()
}

func (c *CacheManager) updateHealth() {
	res, err := c.router.RunArgs([]string{"/system/resource/print"})
	c.mu.Lock()
	defer c.mu.Unlock()

	if err != nil {
		c.Connected = false
		clear(c.Health)
		return
	}

	c.Connected = true
	if len(res.Re) > 0 {
		maps.Copy(c.Health, res.Re[0].Map)
	}
}

func (c *CacheManager) updateLeases() {
	res, err := c.router.RunArgs([]string{"/ip/dhcp-server/lease/print"})
	if err != nil {
		log.Printf("Failed to update DHCP leases: %v", err)
		c.mu.Lock()
		c.Leases = nil
		c.mu.Unlock()
		return
	}
	var leases []map[string]string
	for _, re := range res.Re {
		leases = append(leases, re.Map)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Leases = leases
}

func (c *CacheManager) updateRouting() {
	resTables, err1 := c.router.RunArgs([]string{"/routing/table/print"})
	resRules, err2 := c.router.RunArgs([]string{"/routing/rule/print"})

	if err1 != nil || err2 != nil {
		log.Printf("Failed to update routing data: %v, %v", err1, err2)
		c.mu.Lock()
		c.RoutingTables = nil
		c.RoutingRules = nil
		c.mu.Unlock()
		return
	}

	var tables []map[string]string
	for _, re := range resTables.Re {
		tables = append(tables, re.Map)
	}

	var rules []map[string]string
	for _, re := range resRules.Re {
		rules = append(rules, re.Map)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.RoutingTables = tables
	c.RoutingRules = rules
}

func (c *CacheManager) updateBridgeHosts() {
	res, err := c.router.RunArgs([]string{"/interface/bridge/host/print"})
	if err != nil {
		log.Printf("Failed to update bridge hosts: %v", err)
		c.mu.Lock()
		c.BridgeHosts = nil
		c.mu.Unlock()
		return
	}
	hosts := make(map[string]string)
	for _, re := range res.Re {
		mac := re.Map["mac-address"]
		if mac != "" {
			hosts[strings.ToLower(mac)] = re.Map["on-interface"]
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.BridgeHosts = hosts
}

func (c *CacheManager) GetIPInfo(userIP string) (map[string]string, string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var lease map[string]string
	for _, l := range c.Leases {
		if l["address"] == userIP {
			lease = l
			break
		}
	}

	if lease == nil {
		return nil, "", false
	}

	mac := lease["active-mac-address"]
	if mac == "" {
		mac = lease["mac-address"]
	}

	bridgePort := c.BridgeHosts[strings.ToLower(mac)]
	return lease, bridgePort, true
}

//go:embed all:frontend/dist
var staticFiles embed.FS

var Version = "dev-build"

const defaultDialTimeout = 5 * time.Second

func dial(config Config) (*routeros.Client, error) {
	timeout := config.dialTimeout
	if timeout <= 0 {
		timeout = defaultDialTimeout
	}
	address := fmt.Sprintf("%s:%d", config.Router.Host, config.Router.Port)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var conn net.Conn
	var err error
	if config.Router.UseTLS {
		tlsConfig, err := buildTLSConfig(config)
		if err != nil {
			return nil, err
		}
		conn, err = (&tls.Dialer{Config: tlsConfig}).DialContext(ctx, "tcp", address)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, fmt.Errorf("could not connect to router os: %w", err)
	}

	// Login runs in sync mode, where the library ignores ctx on reads, so a
	// silently hung router would block forever without a connection deadline.
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		conn.Close()
		return nil, fmt.Errorf("set dial deadline: %w", err)
	}
	client, err := routeros.NewClient(conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("could not create router os client: %w", err)
	}
	if err := client.Login(config.Router.Username, config.Router.Password); err != nil {
		client.Close()
		return nil, fmt.Errorf("could not login: %w", err)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		client.Close()
		return nil, fmt.Errorf("clear dial deadline: %w", err)
	}
	return client, nil
}

func buildTLSConfig(config Config) (*tls.Config, error) {
	tlsConfig := &tls.Config{}
	if config.Router.CAFile == "" {
		tlsConfig.InsecureSkipVerify = config.Router.InsecureTLS //nolint:gosec // explicit opt-in
		return tlsConfig, nil
	}

	pemData, err := os.ReadFile(config.Router.CAFile)
	if err != nil {
		return nil, fmt.Errorf("read caFile: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemData) {
		return nil, fmt.Errorf("caFile %q contains no PEM certificates", config.Router.CAFile)
	}
	tlsConfig.RootCAs = roots
	return tlsConfig, nil
}

func fatal(log *slog.Logger, message string, err error) {
	log.Error(message, slog.Any("error", err))
	os.Exit(2)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{
		"status":  "error",
		"message": message,
	})
}

func parseTrustedProxies(entries []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy %q", entry)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

const (
	rateLimitReadBurst   = 20
	rateLimitReadRefill  = 5.0
	rateLimitWriteBurst  = 5
	rateLimitWriteRefill = 0.5
	rateLimitIdleTTL     = 10 * time.Minute
	rateLimitSweepEvery  = time.Minute
)

type bucketConfig struct {
	burst  float64
	refill float64
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func (b *tokenBucket) take(cfg bucketConfig, now time.Time) bool {
	if now.After(b.last) {
		b.tokens += now.Sub(b.last).Seconds() * cfg.refill
		if b.tokens > cfg.burst {
			b.tokens = cfg.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (b *tokenBucket) retryAfter(cfg bucketConfig, now time.Time) time.Duration {
	missing := 1 - b.tokens
	if missing <= 0 {
		return 0
	}
	d := time.Duration(missing / cfg.refill * float64(time.Second))
	if d < time.Second {
		d = time.Second
	}
	return d
}

type rateEntry struct {
	read     tokenBucket
	write    tokenBucket
	lastSeen time.Time
}

type rateLimiter struct {
	mu        sync.Mutex
	entries   map[string]*rateEntry
	read      bucketConfig
	write     bucketConfig
	now       func() time.Time
	lastSweep time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{
		entries: make(map[string]*rateEntry),
		read:    bucketConfig{burst: rateLimitReadBurst, refill: rateLimitReadRefill},
		write:   bucketConfig{burst: rateLimitWriteBurst, refill: rateLimitWriteRefill},
		now:     time.Now,
	}
}

func (l *rateLimiter) allow(key string, write bool) (time.Duration, bool) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastSweep) >= rateLimitSweepEvery {
		l.lastSweep = now
		for k, entry := range l.entries {
			if now.Sub(entry.lastSeen) > rateLimitIdleTTL {
				delete(l.entries, k)
			}
		}
	}

	entry, ok := l.entries[key]
	if !ok {
		entry = &rateEntry{
			read:  tokenBucket{tokens: l.read.burst, last: now},
			write: tokenBucket{tokens: l.write.burst, last: now},
		}
		l.entries[key] = entry
	}
	entry.lastSeen = now

	cfg := l.read
	bucket := &entry.read
	if write {
		cfg = l.write
		bucket = &entry.write
	}
	if bucket.take(cfg, now) {
		return 0, true
	}
	return bucket.retryAfter(cfg, now), false
}

func withRateLimit(next http.Handler, limiter *rateLimiter, config Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			userIP := requestUserIP(r, config.trustedProxies)
			isWrite := r.Method == http.MethodPost || r.Method == http.MethodPut ||
				r.Method == http.MethodPatch || r.Method == http.MethodDelete
			if retryAfter, ok := limiter.allow(userIP, isWrite); !ok {
				seconds := int(retryAfter.Seconds())
				if seconds < 1 {
					seconds = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
				writeJSONError(w, http.StatusTooManyRequests, "rate limit exceeded")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func withJSONContentType(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if strings.HasPrefix(r.URL.Path, "/api/") {
				mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err != nil || mediaType != "application/json" {
					writeJSONError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isTrustedProxy(ip string, trustedProxies []netip.Prefix) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range trustedProxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func requestUserIP(r *http.Request, trustedProxies []netip.Prefix) string {
	remoteIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteIP = r.RemoteAddr
	}
	if addr, err := netip.ParseAddr(remoteIP); err == nil {
		remoteIP = addr.Unmap().String()
	}

	if !isTrustedProxy(remoteIP, trustedProxies) {
		return remoteIP
	}

	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return remoteIP
	}

	// Our proxies append addresses, so the first untrusted hop from the right
	// is the real client. The leftmost value is client-supplied and spoofable.
	ips := strings.Split(xff, ",")
	for i := len(ips) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(ips[i]))
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		if isTrustedProxy(addr.String(), trustedProxies) {
			continue
		}
		return addr.String()
	}

	return remoteIP
}

type routerRunner interface {
	RunArgs(args []string) (*routeros.Reply, error)
}

func isClientLookupRule(rule map[string]string, userIP string) bool {
	return rule["src-address"] == userIP+"/32" &&
		rule["action"] == "lookup" &&
		rule["dst-address"] == "" &&
		rule["interface"] == "" &&
		rule["routing-mark"] == "" &&
		rule["chain"] == "" &&
		rule["disabled"] != "true"
}

func newMux(config Config, router routerRunner, cache *CacheManager) http.Handler {
	mux := http.NewServeMux()
	var portMappingMu sync.Mutex

	// Serve embedded static files (React build)
	distFS, err := fs.Sub(staticFiles, "frontend/dist")
	if err != nil {
		log.Println("Failed to create sub filesystem:", err)
	}
	fileServer := http.FileServer(http.FS(distFS))

	// SPA fallback: serve index.html for all non-API routes
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Try to serve the file; if it doesn't exist, serve index.html
		_, err := distFS.Open(r.URL.Path[1:])
		if err != nil {
			// Serve index.html for SPA routing
			r.URL.Path = "/"
		}
		fileServer.ServeHTTP(w, r)
	})

	mux.HandleFunc("/api/ip-rule-tables", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		cache.mu.RLock()
		tables := cache.RoutingTables
		cache.mu.RUnlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"data":   tables,
		})
	})

	mux.HandleFunc("/api/ip-rule", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		userIP := requestUserIP(r, config.trustedProxies)

		if r.Method == http.MethodPost {
			var data map[string]string
			err := json.NewDecoder(r.Body).Decode(&data)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			defer r.Body.Close()

			if data["table"] == "" || data[".id"] == "" {
				writeJSONError(w, http.StatusBadRequest, "table and .id are required")
				return
			}

			// Verify ownership
			checkRes, err := router.RunArgs([]string{"/routing/rule/print", "?.id=" + data[".id"]})
			owned := false
			if err == nil {
				for _, re := range checkRes.Re {
					if isClientLookupRule(re.Map, userIP) {
						owned = true
						break
					}
				}
			}
			if !owned {
				writeJSONError(w, http.StatusForbidden, "rule not found or access denied")
				return
			}

			_, err = router.RunArgs([]string{"/routing/rule/set", "=.id=" + data[".id"], "=table=" + data["table"]})
			if err != nil {
				log.Println("Operation failed", err)
				writeJSONError(w, http.StatusBadGateway, "failed to update rule")
				return
			}
			// Trigger immediate update
			go cache.updateRouting()
		}

		cache.mu.RLock()
		allRules := cache.RoutingRules
		cache.mu.RUnlock()

		var ipRule map[string]any

		for _, v := range allRules {
			if isClientLookupRule(v, userIP) {
				ipRule = map[string]any{
					".id":         v[".id"],
					"src-address": v["src-address"],
					"disabled":    v["disabled"],
					"table":       v["table"],
				}

				break
			}
		}

		if ipRule != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"status": "ok",
				"data":   ipRule,
			})

			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"data":   nil,
		})
	})

	mux.HandleFunc("/api/ip-info", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		userIP := requestUserIP(r, config.trustedProxies)

		lease, bridgePort, ok := cache.GetIPInfo(userIP)
		if !ok {
			log.Printf("No lease found for IP: %s", userIP)
			writeJSON(w, http.StatusNotFound, map[string]any{
				"status":  "error",
				"message": "ip not found",
				"data": map[string]any{
					"user-ip": userIP,
				},
			})
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"data": map[string]any{
				"user-ip":     userIP,
				"bridge-port": bridgePort,
				"lease":       lease,
			},
		})
	})

	mux.HandleFunc("/api/dhcp-make-static", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		userIP := requestUserIP(r, config.trustedProxies)

		addr, err := netip.ParseAddr(userIP)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid IP address format")
			return
		}

		if !addr.Is4() {
			writeJSONError(w, http.StatusBadRequest, "invalid IP address family")
			return
		}

		// Use cache for existence check
		lease, _, ok := cache.GetIPInfo(userIP)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "lease not found")
			return
		}

		leaseId := lease[".id"]
		leaseDynamic := lease["dynamic"]

		if leaseDynamic == "false" {
			writeJSONError(w, http.StatusConflict, "lease is not dynamic")
			return
		}

		_, err = router.RunArgs([]string{"/ip/dhcp-server/lease/make-static", "=.id=" + leaseId})
		if err != nil {
			log.Println("Operation failed", err)
			writeJSONError(w, http.StatusBadGateway, "failed to make lease static")
			return
		}

		// Trigger immediate update and verify
		cache.updateLeases()

		lease, _, ok = cache.GetIPInfo(userIP)
		if !ok || lease["dynamic"] == "true" {
			writeJSONError(w, http.StatusInternalServerError, "failed to validate lease static")
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"message": "Lease made static",
		})
	})

	mux.HandleFunc("/api/port-mapping", func(w http.ResponseWriter, r *http.Request) {
		if !config.Features.PortMapping {
			writeJSONError(w, http.StatusForbidden, "Port mapping feature is disabled")
			return
		}

		userIP := requestUserIP(r, config.trustedProxies)

		switch r.Method {
		case http.MethodGet:
			res, err := router.RunArgs([]string{"/ip/firewall/nat/print", "?action=dst-nat", "?to-addresses=" + userIP})
			if err != nil {
				writeJSONError(w, http.StatusBadGateway, "failed to get nat rules")
				return
			}
			var rules []map[string]string
			for _, re := range res.Re {
				// Show all dst-nat rules for this IP, regardless of comment
				extPort := re.Map["dst-port"]
				intPort := re.Map["to-ports"]
				if intPort == "" {
					intPort = extPort // Common in some NAT setups
				}

				rules = append(rules, map[string]string{
					".id":          re.Map[".id"],
					"protocol":     re.Map["protocol"],
					"externalPort": extPort,
					"internalPort": intPort,
					"disabled":     re.Map["disabled"],
					"comment":      re.Map["comment"],
					"dynamic":      re.Map["dynamic"],
				})
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "data": rules})

		case http.MethodPost:
			var data map[string]string
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			proto := data["protocol"]
			extPort := data["externalPort"]
			intPort := data["internalPort"]
			comment := strings.TrimSpace(data["comment"])
			if proto == "" || extPort == "" || intPort == "" {
				writeJSONError(w, http.StatusBadRequest, "protocol, externalPort, and internalPort are required")
				return
			}
			if ep, err := strconv.Atoi(extPort); err != nil || ep < 1 || ep > 65535 {
				writeJSONError(w, http.StatusBadRequest, "externalPort must be a valid port number (1-65535)")
				return
			}
			if ip, err := strconv.Atoi(intPort); err != nil || ip < 1 || ip > 65535 {
				writeJSONError(w, http.StatusBadRequest, "internalPort must be a valid port number (1-65535)")
				return
			}
			if comment == "" {
				comment = fmt.Sprintf("pm-%s-%s-%s", userIP, proto, extPort)
			}

			// Serialize check+add so two requests cannot both pass the check.
			portMappingMu.Lock()
			defer portMappingMu.Unlock()

			// Check if the external port is already in use for this protocol
			checkRes, err := router.RunArgs([]string{
				"/ip/firewall/nat/print",
				"?action=dst-nat",
				"?protocol=" + proto,
				"?dst-port=" + extPort,
			})
			if err != nil {
				log.Printf("Failed to check existing port mappings: %v", err)
				writeJSONError(w, http.StatusBadGateway, "failed to check existing port mappings")
				return
			}
			for _, re := range checkRes.Re {
				if re.Map["disabled"] != "true" {
					writeJSONError(w, http.StatusConflict, fmt.Sprintf("Port %s/%s is already mapped by another rule", extPort, proto))
					return
				}
			}

			_, err = router.RunArgs([]string{
				"/ip/firewall/nat/add",
				"=chain=dstnat",
				"=action=dst-nat",
				"=to-addresses=" + userIP,
				"=to-ports=" + intPort,
				"=protocol=" + proto,
				"=dst-port=" + extPort,
				"=comment=" + comment,
			})
			if err != nil {
				writeJSONError(w, http.StatusBadGateway, "failed to add nat rule")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})

		case http.MethodPut, http.MethodPatch:
			var data map[string]string
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			id := data[".id"]
			if id == "" {
				writeJSONError(w, http.StatusBadRequest, ".id is required")
				return
			}

			// Verify ownership
			checkRes, err := router.RunArgs([]string{"/ip/firewall/nat/print", "?.id=" + id})
			if err != nil || len(checkRes.Re) == 0 || checkRes.Re[0].Map["to-addresses"] != userIP {
				writeJSONError(w, http.StatusForbidden, "rule not found or access denied")
				return
			}

			setArgs := []string{"/ip/firewall/nat/set", "=.id=" + id}
			if disabled, ok := data["disabled"]; ok {
				value := "no"
				if disabled == "true" || disabled == "yes" {
					value = "yes"
				}
				setArgs = append(setArgs, "=disabled="+value)
			}
			if comment, ok := data["comment"]; ok {
				setArgs = append(setArgs, "=comment="+strings.TrimSpace(comment))
			}
			if len(setArgs) > 2 {
				if _, err = router.RunArgs(setArgs); err != nil {
					writeJSONError(w, http.StatusBadGateway, "failed to update rule")
					return
				}
			}

			writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})

		case http.MethodDelete:
			var data map[string]string
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			id := data[".id"]
			if id == "" {
				writeJSONError(w, http.StatusBadRequest, ".id is required")
				return
			}

			// Verify ownership
			checkRes, err := router.RunArgs([]string{"/ip/firewall/nat/print", "?.id=" + id})
			if err != nil || len(checkRes.Re) == 0 || checkRes.Re[0].Map["to-addresses"] != userIP {
				writeJSONError(w, http.StatusForbidden, "rule not found or access denied")
				return
			}

			_, err = router.RunArgs([]string{"/ip/firewall/nat/remove", "=.id=" + id})
			if err != nil {
				writeJSONError(w, http.StatusBadGateway, "failed to remove rule")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})

		default:
			w.Header().Set("Allow", "GET, POST, PUT, DELETE")
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	})
	mux.HandleFunc("/api/health", handleHealth(config, cache))
	return withJSONContentType(mux)
}

func main() {
	viper.SetConfigName("config")
	viper.SetConfigType("yaml")
	viper.AddConfigPath(".")

	viper.SetDefault("server.host", "0.0.0.0")
	viper.SetDefault("server.port", 8080)
	viper.SetDefault("router.host", "192.168.88.1")
	viper.SetDefault("router.port", 8728)
	viper.SetDefault("router.username", "admin")
	viper.SetDefault("router.password", "")
	viper.SetDefault("router.useTLS", false)
	viper.SetDefault("features.portMapping", true)

	if err := viper.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); ok {
			log.Println("No config file found, using defaults/env only")

		} else {
			log.Fatalf("Error reading config file: %s", err)
		}
	}

	var config Config
	if err := viper.Unmarshal(&config); err != nil {
		log.Fatalf("Unable to decode into struct: %v", err)
	}
	trustedProxies, err := parseTrustedProxies(config.Server.TrustedProxies)
	if err != nil {
		log.Fatalf("Invalid server.trustedProxies: %v", err)
	}
	config.trustedProxies = trustedProxies

	logLevel := slog.LevelInfo
	if config.Router.Debug {
		logLevel = slog.LevelDebug
	}

	handler := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		AddSource: true,
		Level:     logLevel,
	})

	slogger := slog.New(handler)

	router := NewRouterManager(config, handler)
	cache := NewCacheManager(router)
	cache.StartPolling(context.Background())

	if config.Features.PortMapping {
		go func() {
			time.Sleep(2 * time.Second) // Wait for initial connection
			res, err := router.RunArgs([]string{"/ip/firewall/filter/print"})
			if err != nil {
				return
			}

			found := false
			for _, re := range res.Re {
				action := re.Map["action"]
				natState := re.Map["connection-nat-state"]
				comment := strings.ToLower(re.Map["comment"])

				// Pattern 1: Explicit accept for dstnat
				if action == "accept" && natState == "dstnat" {
					found = true
					break
				}
				// Pattern 2: Drop all from WAN not DSTNATed (default config)
				// The API usually returns negated values with a prefix or as a separate property,
				// but often the comment is the most reliable indicator if the logic is complex.
				// We also check for 'drop' and '!dstnat' if the API provides it that way.
				if action == "drop" && (natState == "!dstnat" || strings.Contains(comment, "not dstnated")) {
					found = true
					break
				}
			}

			if !found {
				log.Println("WARNING: Port mapping feature enabled, but no global allow rule found for dstnat. Suggest running: /ip firewall filter add action=accept chain=forward connection-nat-state=dstnat comment=\"allow dstnat\"")
			}
		}()
	}

	mux := newMux(config, router, cache)

	log.Printf("Router Manager %s", Version)
	log.Printf("Server listening on http://%s:%d", config.Server.Host, config.Server.Port)

	server := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", config.Server.Host, config.Server.Port),
		Handler:           withRateLimit(http.MaxBytesHandler(mux, 1<<20), newRateLimiter(), config),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal(slogger, "Could not start server", err)
	}
}

func handleHealth(config Config, cache *CacheManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		userIP := requestUserIP(r, config.trustedProxies)

		cache.mu.RLock()
		info := make(map[string]string)
		maps.Copy(info, cache.Health)
		isConnected := cache.Connected
		cache.mu.RUnlock()

		status := "ok"
		if !isConnected {
			status = "error"
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"status":    status,
			"version":   Version,
			"connected": isConnected,
			"data": map[string]any{
				"user-ip": userIP,
				"info":    info,
			},
		})
	}
}
