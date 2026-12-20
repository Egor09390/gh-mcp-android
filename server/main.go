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
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/tsnet"
)

var appVersion = "v2.0.0"

type ServerConfig struct {
	Hostname   string
	StateDir   string
	HomeDir    string
	StateFile  string
	GhBin      string
	GhToken    string
	McpSecret  string
	TsAuthKey  string
	ControlAdr string
}

type RuntimeState struct {
	Phase       string `json:"phase"`
	Status      string `json:"status"`
	Version     string `json:"version"`
	PID         int    `json:"pid"`
	Hostname    string `json:"hostname"`
	PublicBase  string `json:"public_base,omitempty"`
	MCPURL      string `json:"mcp_url,omitempty"`
	ActionURL   string `json:"action_url,omitempty"`
	ActionLabel string `json:"action_label,omitempty"`
	StartedAt   int64  `json:"started_at"`
	UpdatedAt   int64  `json:"updated_at"`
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
	state      RuntimeState
	mu         sync.RWMutex
}

func (s *MCPServer) updateState(fn func(*RuntimeState)) {
	s.mu.Lock()
	fn(&s.state)
	s.state.UpdatedAt = time.Now().Unix()
	snap := s.state
	s.mu.Unlock()

	if s.cfg.StateFile == "" {
		return
	}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}
	tmp := s.cfg.StateFile + ".tmp"
	if os.WriteFile(tmp, b, 0644) == nil {
		_ = os.Rename(tmp, s.cfg.StateFile)
	}
}

var loginURLPattern = regexp.MustCompile(`https://login\.tailscale\.com/a/[0-9A-Za-z]+`)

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
	log.Printf("[HTTP] %s %s ua=%q", r.Method, redactPath(r.URL.Path), r.Header.Get("User-Agent"))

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
			"service": "gh-mcp-ksu",
			"version": appVersion,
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

func (s *MCPServer) listenFunnel(srv *tsnet.Server, lc *local.Client) net.Listener {
	lastMsg := ""
	for {
		ln, err := srv.ListenFunnel("tcp", ":443")
		if err == nil {
			log.Printf("[funnel] listening on :443")
			return ln
		}
		if msg := err.Error(); msg != lastMsg {
			lastMsg = msg
			log.Printf("[funnel] error: %s", msg)
			helpURL := ""
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			if resp, qerr := lc.QueryFeature(ctx, "funnel"); qerr == nil && resp != nil && resp.URL != "" {
				helpURL = resp.URL
				log.Printf("[funnel] enable URL: %s", helpURL)
			}
			cancel()
			s.updateState(func(st *RuntimeState) {
				st.Phase = "action"
				st.Status = "Enable Funnel in Tailscale console"
				if helpURL != "" {
					st.ActionURL = helpURL
					st.ActionLabel = "Enable Tailscale Funnel"
				}
			})
		}
		time.Sleep(5 * time.Second)
	}
}

func (s *MCPServer) warmCert(lc *local.Client, domain string) {
	backoff := 10 * time.Second
	for {
		log.Printf("[cert] provisioning TLS cert for %s", domain)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		_, _, err := lc.CertPair(ctx, domain)
		cancel()
		if err == nil {
			log.Printf("[cert] TLS cert ready for %s", domain)
			s.updateState(func(st *RuntimeState) {
				st.Phase = "ready"
				st.Status = "READY · Funnel + TLS active"
				st.ActionURL = ""
				st.ActionLabel = ""
			})
			return
		}
		log.Printf("[cert] error: %v", err)
		s.updateState(func(st *RuntimeState) {
			st.Phase = "starting"
			st.Status = "Cert retry: " + err.Error()
		})
		time.Sleep(backoff)
		if backoff < 5*time.Minute {
			backoff *= 2
		}
	}
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println(appVersion)
			return
		case "check-update":
			os.Exit(runCheckUpdate())
		case "self-update":
			os.Exit(runSelfUpdate())
		}
	}

	log.SetOutput(os.Stderr)
	setupAndroidNetworkEnv()

	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		dataDir = "/data/adb/gh-mcp"
	}
	stateDir := os.Getenv("TS_STATE_DIR")
	if stateDir == "" {
		stateDir = filepath.Join(dataDir, "tsnet-state")
	}
	homeDir := os.Getenv("APP_HOME_DIR")
	if homeDir == "" {
		homeDir = filepath.Join(dataDir, "home")
	}
	stateFile := os.Getenv("STATE_FILE")
	if stateFile == "" {
		stateFile = filepath.Join(dataDir, "state.json")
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

	cfg := ServerConfig{
		Hostname:  hostname,
		StateDir:  stateDir,
		HomeDir:   homeDir,
		StateFile: stateFile,
		GhBin:     ghBin,
		GhToken:   strings.TrimSpace(os.Getenv("GH_TOKEN")),
		McpSecret: strings.TrimSpace(os.Getenv("MCP_SECRET")),
		TsAuthKey: strings.TrimSpace(os.Getenv("TS_AUTHKEY")),
	}

	now := time.Now().Unix()
	app := &MCPServer{
		cfg: cfg,
		state: RuntimeState{
			Phase:     "starting",
			Status:    "Starting Tailscale tsnet...",
			Version:   appVersion,
			PID:       os.Getpid(),
			Hostname:  hostname,
			StartedAt: now,
			UpdatedAt: now,
		},
	}
	app.updateState(func(_ *RuntimeState) {})

	log.Printf("[ghmcp] starting %s hostname=%s pid=%d", appVersion, hostname, os.Getpid())

	srv := &tsnet.Server{
		Hostname: hostname,
		Dir:      stateDir,
		AuthKey:  cfg.TsAuthKey,
		UserLogf: func(format string, args ...any) {
			line := fmt.Sprintf(format, args...)
			log.Printf("[tsnet] %s", strings.ReplaceAll(line, "\n", " "))
			if u := loginURLPattern.FindString(line); u != "" {
				log.Printf("[tsnet] login URL: %s", u)
				app.updateState(func(st *RuntimeState) {
					st.Phase = "action"
					st.Status = "Tailscale login required"
					st.ActionURL = u
					st.ActionLabel = "Open Tailscale Login"
				})
			}
		},
	}
	defer srv.Close()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		sig := <-sigCh
		log.Printf("[ghmcp] received signal %v, shutting down", sig)
		app.updateState(func(st *RuntimeState) {
			st.Phase = "stopped"
			st.Status = "Stopped"
			st.PID = 0
		})
		_ = srv.Close()
		os.Exit(0)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	st, err := srv.Up(ctx)
	cancel()
	if err != nil {
		log.Printf("[tsnet] Up failed: %v", err)
		app.updateState(func(s *RuntimeState) {
			s.Phase = "error"
			s.Status = "tsnet failed: " + err.Error()
		})
		os.Exit(1)
	}

	dnsName := strings.TrimSuffix(st.Self.DNSName, ".")
	app.publicBase = "https://" + dnsName
	mcpURL := app.publicBase + "/mcp"
	if cfg.McpSecret != "" {
		mcpURL = fmt.Sprintf("%s/s/%s/mcp", app.publicBase, cfg.McpSecret)
	}
	log.Printf("[ghmcp] MCP URL: %s", mcpURL)
	app.updateState(func(s *RuntimeState) {
		s.Phase = "starting"
		s.Status = "Tunnel up, opening Funnel & TLS..."
		s.PublicBase = app.publicBase
		s.MCPURL = mcpURL
		s.ActionURL = ""
		s.ActionLabel = ""
	})

	lc, err := srv.LocalClient()
	if err != nil {
		log.Fatalf("LocalClient: %v", err)
	}
	app.mu.Lock()
	app.lc = lc
	app.mu.Unlock()

	watchCtx, watchCancel := context.WithCancel(context.Background())
	defer watchCancel()
	go startNetworkWatcher(watchCtx, func() *local.Client {
		app.mu.RLock()
		defer app.mu.RUnlock()
		return app.lc
	})

	ln := app.listenFunnel(srv, lc)
	defer ln.Close()

	go app.warmCert(lc, dnsName)

	httpSrv := &http.Server{
		Handler:           app,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Fatalf("http.Serve: %v", httpSrv.Serve(ln))
}
