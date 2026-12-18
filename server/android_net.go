package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime"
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
	mu   sync.RWMutex
	list []netmon.Interface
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

func updateAndroidIfaces(raw, defIface string) {
	var order []string
	byName := map[string][]net.Addr{}
	for _, part := range strings.Split(raw, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		name := strings.TrimSpace(kv[0])
		ip, ipNet, err := net.ParseCIDR(strings.TrimSpace(kv[1]))
		if err != nil || name == "" || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		ipNet.IP = ip
		if _, ok := byName[name]; !ok {
			order = append(order, name)
		}
		byName[name] = append(byName[name], ipNet)
	}
	var out []netmon.Interface
	for i, name := range order {
		out = append(out, netmon.Interface{
			Interface: &net.Interface{
				Index: i + 1,
				MTU:   1500,
				Name:  name,
				Flags: net.FlagUp | net.FlagRunning | net.FlagMulticast,
			},
			AltAddrs: byName[name],
		})
	}
	if len(out) == 0 {
		out = fallbackIfaces()
		if defIface == "" {
			defIface = "wlan0"
		}
	} else if defIface == "" {
		defIface = order[0]
	}
	ifaceState.mu.Lock()
	ifaceState.list = out
	ifaceState.mu.Unlock()
	setDefaultRouteInterface(defIface)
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
	updateAndroidDNS(os.Getenv("ANDROID_DNS"))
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
	updateAndroidIfaces(os.Getenv("ANDROID_IFACES"), os.Getenv("ANDROID_DEFAULT_IFACE"))
	netmon.RegisterInterfaceGetter(getAndroidIfaces)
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
