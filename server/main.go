package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/tsnet"
)

type ServerConfig struct {
	Hostname   string
	StateDir   string
	HomeDir    string
	GhBin      string
	GhToken    string
	McpSecret  string
	TsAuthKey  string
	ControlAdr string
}

func (c ServerConfig) ghEnv() []string {
	env := append([]string(nil), os.Environ()...)
	set := func(k, v string) {
		if v == "" {
			return
		}
		prefix := k + "="
		for i, e := range env {
			if strings.HasPrefix(e, prefix) {
				env[i] = prefix + v
				return
			}
		}
		env = append(env, prefix+v)
	}
	set("GH_TOKEN", c.GhToken)
	set("GITHUB_TOKEN", c.GhToken)
	set("HOME", c.HomeDir)
	set("XDG_CONFIG_HOME", filepath.Join(c.HomeDir, ".config"))
	set("GH_NO_UPDATE_NOTIFIER", "1")
	set("GH_PROMPT_DISABLED", "1")
	set("NO_COLOR", "1")
	return env
}

type MCPServer struct {
	cfg        ServerConfig
	publicBase string
	lc         *local.Client
	mu         sync.RWMutex
}

var loginURLPattern = regexp.MustCompile(`https://login\.tailscale\.com/a/[0-9A-Za-z]+`)

func emit(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "@EVENT %s\n", fmt.Sprintf(format, args...))
}

func userLogf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	log.Printf("[tsnet] %s", strings.ReplaceAll(line, "\n", " "))
	if u := loginURLPattern.FindString(line); u != "" {
		emit("TS_LOGIN_URL=%s", u)
	}
}

func setCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Mcp-Session-Id, MCP-Protocol-Version")
	w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, HEAD, OPTIONS")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	setCORS(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func secretMatch(a, b string) bool {
	if a == "" || b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *MCPServer) isAuthorized(r *http.Request, pathSecret string) bool {
	if s.cfg.McpSecret == "" {
		return true
	}
	if secretMatch(pathSecret, s.cfg.McpSecret) {
		return true
	}
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		if secretMatch(strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")), s.cfg.McpSecret) {
			return true
		}
	}
	if secretMatch(r.URL.Query().Get("token"), s.cfg.McpSecret) {
		return true
	}
	return false
}

func redactPath(p string) string {
	if strings.HasPrefix(p, "/s/") {
		rest := strings.TrimPrefix(p, "/s/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) == 2 {
			return "/s/***/" + parts[1]
		}
		return "/s/***"
	}
	return p
}

func (s *MCPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setCORS(w)
	log.Printf("[HTTP] %s %s accept=%q ua=%q", r.Method, redactPath(r.URL.Path), r.Header.Get("Accept"), r.Header.Get("User-Agent"))

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	path := r.URL.Path
	if path == "/" || path == "/health" || path == "/health/" {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"service": "gh-mcp-android",
			"version": "1.0.3",
		})
		return
	}
	if path == "/mcp" || path == "/mcp/" {
		if !s.isAuthorized(r, "") {
			log.Printf("[HTTP] 401 unauthorized on %s", redactPath(path))
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		s.handleMCP(w, r)
		return
	}
	if strings.HasPrefix(path, "/s/") {
		rest := strings.TrimPrefix(path, "/s/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) == 2 && (parts[1] == "mcp" || parts[1] == "mcp/") {
			if !s.isAuthorized(r, parts[0]) {
				log.Printf("[HTTP] 401 unauthorized on /s/***/mcp")
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			s.handleMCP(w, r)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
}

func (s *MCPServer) serveControl() {
	mux := http.NewServeMux()
	mux.HandleFunc("/network", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			DNS          string `json:"dns"`
			Ifaces       string `json:"ifaces"`
			DefaultIface string `json:"default_iface"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		if p.DNS != "" {
			updateAndroidDNS(p.DNS)
		}
		if p.Ifaces != "" {
			updateAndroidIfaces(p.Ifaces, p.DefaultIface)
		}
		s.mu.RLock()
		lc := s.lc
		s.mu.RUnlock()
		if lc != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = triggerLocalRebind(ctx, lc)
			}()
		}
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Addr: s.cfg.ControlAdr, Handler: mux}
	if err := srv.ListenAndServe(); err != nil {
		log.Printf("[control] %v", err)
	}
}

func listenFunnel(srv *tsnet.Server, lc *local.Client) net.Listener {
	lastMsg := ""
	for {
		ln, err := srv.ListenFunnel("tcp", ":443")
		if err == nil {
			emit("FUNNEL_LISTENING")
			return ln
		}
		if msg := err.Error(); msg != lastMsg {
			lastMsg = msg
			emit("FUNNEL_ERROR=%s", msg)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			if resp, qerr := lc.QueryFeature(ctx, "funnel"); qerr == nil && resp != nil && resp.URL != "" {
				emit("FUNNEL_HELP_URL=%s", resp.URL)
			}
			cancel()
		}
		time.Sleep(5 * time.Second)
	}
}

func warmCert(lc *local.Client, domain string) {
	backoff := 10 * time.Second
	for {
		emit("CERT_PROVISIONING=%s", domain)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		_, _, err := lc.CertPair(ctx, domain)
		cancel()
		if err == nil {
			emit("CERT_READY=%s", domain)
			return
		}
		emit("CERT_ERROR=%s", err.Error())
		time.Sleep(backoff)
		if backoff < 5*time.Minute {
			backoff *= 2
		}
	}
}

func main() {
	log.SetOutput(os.Stderr)
	setupAndroidNetworkEnv()

	stateDir := os.Getenv("TS_STATE_DIR")
	if stateDir == "" {
		stateDir = "./tsnet-state"
	}
	homeDir := os.Getenv("APP_HOME_DIR")
	if homeDir == "" {
		homeDir = filepath.Join(stateDir, "home")
	}
	_ = os.MkdirAll(stateDir, 0700)
	_ = os.MkdirAll(homeDir, 0700)

	hostname := strings.TrimSpace(os.Getenv("TS_HOSTNAME"))
	if hostname == "" {
		hostname = "gh-mcp"
	}
	ghBin := os.Getenv("GH_BIN")
	if ghBin == "" {
		ghBin = "gh"
	}
	controlAddr := os.Getenv("CONTROL_ADDR")
	if controlAddr == "" {
		controlAddr = "127.0.0.1:18790"
	}

	cfg := ServerConfig{
		Hostname:   hostname,
		StateDir:   stateDir,
		HomeDir:    homeDir,
		GhBin:      ghBin,
		GhToken:    strings.TrimSpace(os.Getenv("GH_TOKEN")),
		McpSecret:  strings.TrimSpace(os.Getenv("MCP_SECRET")),
		TsAuthKey:  strings.TrimSpace(os.Getenv("TS_AUTHKEY")),
		ControlAdr: controlAddr,
	}

	app := &MCPServer{cfg: cfg}
	go app.serveControl()

	emit("STARTING hostname=%s", hostname)

	srv := &tsnet.Server{
		Hostname: hostname,
		Dir:      stateDir,
		AuthKey:  cfg.TsAuthKey,
		UserLogf: userLogf,
	}
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	st, err := srv.Up(ctx)
	cancel()
	if err != nil {
		emit("TS_START_ERROR=%s", err.Error())
		log.Fatalf("tsnet.Up failed: %v", err)
	}

	dnsName := strings.TrimSuffix(st.Self.DNSName, ".")
	app.publicBase = "https://" + dnsName
	emit("PUBLIC_BASE=%s", app.publicBase)
	if cfg.McpSecret != "" {
		emit("MCP_URL=%s/s/%s/mcp", app.publicBase, cfg.McpSecret)
	} else {
		emit("MCP_URL=%s/mcp", app.publicBase)
	}

	lc, err := srv.LocalClient()
	if err != nil {
		log.Fatalf("LocalClient: %v", err)
	}
	app.mu.Lock()
	app.lc = lc
	app.mu.Unlock()

	ln := listenFunnel(srv, lc)
	defer ln.Close()

	go func() {
		warmCert(lc, dnsName)
		emit("READY=%s", app.publicBase)
	}()

	httpSrv := &http.Server{
		Handler:           app,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Fatalf("http.Serve: %v", httpSrv.Serve(ln))
}
