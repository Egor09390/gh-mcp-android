//go:build android

package main

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"
)

func init() {
	var servers []string
	seen := map[string]bool{}
	for _, tok := range strings.FieldsFunc(os.Getenv("ANDROID_DNS"), func(r rune) bool {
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
			servers = append(servers, hp)
		}
	}
	for _, d := range []string{"1.1.1.1:53", "8.8.8.8:53", "9.9.9.9:53"} {
		if !seen[d] {
			seen[d] = true
			servers = append(servers, d)
		}
	}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			dialer := &net.Dialer{Timeout: 3 * time.Second}
			var lastErr error
			for _, s := range servers {
				c, err := dialer.DialContext(ctx, network, s)
				if err == nil {
					return c, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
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
}
