package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn/localapi"
	"tailscale.com/net/netmon"
	"tailscale.com/tsweb"
)

const localRebindPath = "ghmcp-rebind"

func init() {
	localapi.Register(localRebindPath, func(h *localapi.Handler, w http.ResponseWriter, r *http.Request) {
		if !h.PermitWrite {
			http.Error(w, "rebind denied", http.StatusForbidden)
			return
		}
		lb := h.LocalBackend()
		if lb == nil {
			http.Error(w, "backend unavailable", http.StatusServiceUnavailable)
			return
		}
		if nm := lb.NetMon(); nm != nil {
			nm.InjectEvent()
		}
		if lb.MagicConn() != nil {
			if err := lb.DebugRebind(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})

	if runtime.GOOS != "android" {
		return
	}
	localapi.Register("cert/", func(h *localapi.Handler, w http.ResponseWriter, r *http.Request) {
		if !h.PermitWrite && !h.PermitCert {
			http.Error(w, "cert access denied", http.StatusForbidden)
			return
		}
		domain, ok := strings.CutPrefix(r.URL.Path, "/localapi/v0/cert/")
		if !ok || domain == "" {
			http.Error(w, "invalid cert domain", http.StatusBadRequest)
			return
		}
		var minValidity time.Duration
		if s := r.URL.Query().Get("min_validity"); s != "" {
			if d, err := time.ParseDuration(s); err == nil {
				minValidity = d
			}
		}
		pair, err := h.LocalBackend().GetCertPEMWithValidity(r.Context(), domain, minValidity)
		if err != nil {
			log.Printf("[ACME] GetCertPEMWithValidity(%s): %v", domain, err)
			if hs, ok := errors.AsType[tsweb.HTTPStatuser](err); ok {
				resp := hs.HTTPStatus()
				for k, vv := range resp.Header {
					w.Header()[k] = vv
				}
				http.Error(w, resp.Msg, resp.Code)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		switch r.URL.Query().Get("type") {
		case "", "crt", "cert":
			_, _ = w.Write(pair.CertPEM)
		case "key":
			_, _ = w.Write(pair.KeyPEM)
		case "pair":
			_, _ = w.Write(pair.KeyPEM)
			_, _ = w.Write(pair.CertPEM)
		default:
			http.Error(w, "invalid type", http.StatusBadRequest)
		}
	})
}

var dnsState struct {
	mu      sync.RWMutex
	servers []string
}

var defaultDNSServers = []string{"1.1.1.1:53", "8.8.8.8:53", "9.9.9.9:53"}

func getProp(name string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "getprop", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func detectSystemDNS() string {
	var parts []string
	if v := os.Getenv("ANDROID_DNS"); v != "" {
		parts = append(parts, v)
	}
	for _, prop := range []string{"net.dns1", "net.dns2", "net.dns3"} {
		if v := getProp(prop); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, ";")
}

func updateAndroidDNS(raw string) {
	var list []string
	seen := map[string]bool{}
	for _, tok := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ';' || r == ',' || r == ' ' || r == '\t' || r == '\n'
	}) {
		addr, err := netip.ParseAddr(strings.TrimSpace(tok))
		if err != nil || addr.Zone() != "" {
			continue
		}
		addr = addr.Unmap()
		if !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() {
			continue
		}
		hp := net.JoinHostPort(addr.String(), "53")
		if !seen[hp] {
			seen[hp] = true
			list = append(list, hp)
		}
	}
	for _, d := range defaultDNSServers {
		if !seen[d] {
			seen[d] = true
			list = append(list, d)
		}
	}
	dnsState.mu.Lock()
	dnsState.servers = list
	dnsState.mu.Unlock()
}

func dialAndroidDNS(ctx context.Context, network, _ string) (net.Conn, error) {
	dnsState.mu.RLock()
	servers := append([]string(nil), dnsState.servers...)
	dnsState.mu.RUnlock()
	if len(servers) == 0 {
		servers = defaultDNSServers
	}
	d := &net.Dialer{Timeout: 3 * time.Second}
	var lastErr error
	for _, s := range servers {
		c, err := d.DialContext(ctx, network, s)
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

var ifaceState struct {
	mu          sync.RWMutex
	list        []netmon.Interface
	fingerprint string
}

func fallbackIfaces() []netmon.Interface {
	_, ipNet, _ := net.ParseCIDR("192.0.2.2/24")
	ipNet.IP = net.ParseIP("192.0.2.2")
	return []netmon.Interface{{
		Interface: &net.Interface{
			Index: 1,
			MTU:   1500,
			Name:  "wlan0",
			Flags: net.FlagUp | net.FlagRunning | net.FlagMulticast,
		},
		AltAddrs: []net.Addr{ipNet},
	}}
}

func detectDefaultRouteIface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	_ = sc.Scan() // header
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[1] == "00000000" && fields[0] != "lo" {
			return fields[0]
		}
	}
	return ""
}

func refreshSystemIfaces() bool {
	ifaces, err := net.Interfaces()
	var out []netmon.Interface
	var fpParts []string
	defIface := detectDefaultRouteIface()

	if err == nil {
		for _, nif := range ifaces {
			if nif.Flags&net.FlagUp == 0 || nif.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := nif.Addrs()
			if err != nil || len(addrs) == 0 {
				continue
			}
			var valid []net.Addr
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok || ipNet.IP == nil || ipNet.IP.IsLoopback() || ipNet.IP.IsUnspecified() || ipNet.IP.IsLinkLocalUnicast() {
					continue
				}
				valid = append(valid, ipNet)
				fpParts = append(fpParts, nif.Name+"="+ipNet.String())
			}
			if len(valid) == 0 {
				continue
			}
			nifCopy := nif
			out = append(out, netmon.Interface{
				Interface: &nifCopy,
				AltAddrs:  valid,
			})
			if defIface == "" {
				defIface = nif.Name
			}
		}
	}

	if len(out) == 0 {
		out = fallbackIfaces()
		if defIface == "" {
			defIface = "wlan0"
		}
		fpParts = []string{"fallback"}
	}

	sort.Strings(fpParts)
	fp := defIface + "|" + strings.Join(fpParts, ";")

	ifaceState.mu.Lock()
	changed := ifaceState.fingerprint != "" && ifaceState.fingerprint != fp
	ifaceState.list = out
	ifaceState.fingerprint = fp
	ifaceState.mu.Unlock()

	if defIface != "" {
		setDefaultRouteInterface(defIface)
	}
	return changed
}

func getAndroidIfaces() ([]netmon.Interface, error) {
	ifaceState.mu.RLock()
	list := ifaceState.list
	ifaceState.mu.RUnlock()
	if len(list) == 0 {
		return fallbackIfaces(), nil
	}
	return list, nil
}

func setupAndroidNetworkEnv() {
	updateAndroidDNS(detectSystemDNS())
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial:     dialAndroidDNS,
	}
	if os.Getenv("SSL_CERT_DIR") == "" {
		var dirs []string
		for _, d := range []string{"/apex/com.android.conscrypt/cacerts", "/system/etc/security/cacerts"} {
			if st, err := os.Stat(d); err == nil && st.IsDir() {
				dirs = append(dirs, d)
			}
		}
		if len(dirs) > 0 {
			_ = os.Setenv("SSL_CERT_DIR", strings.Join(dirs, ":"))
		}
	}
	_ = refreshSystemIfaces()
	netmon.RegisterInterfaceGetter(getAndroidIfaces)
}

func startNetworkWatcher(ctx context.Context, getLC func() *local.Client) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			updateAndroidDNS(detectSystemDNS())
			if refreshSystemIfaces() {
				log.Printf("[net] network change detected, rebinding tsnet")
				if lc := getLC(); lc != nil {
					rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
					if err := triggerLocalRebind(rctx, lc); err != nil {
						log.Printf("[net] rebind err: %v", err)
					}
					cancel()
				}
			}
		}
	}
}

func triggerLocalRebind(ctx context.Context, lc *local.Client) error {
	if lc == nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://local-tailscaled.sock/localapi/v0/"+localRebindPath, nil)
	if err != nil {
		return err
	}
	resp, err := lc.DoLocalRequest(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("rebind status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}
