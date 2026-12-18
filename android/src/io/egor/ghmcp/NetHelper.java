package io.egor.ghmcp;

import android.content.Context;
import android.net.ConnectivityManager;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.InetAddress;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.List;

public final class NetHelper {
    public static final class Snapshot {
        public final String dns;
        public final String ifaces;
        public final String defaultIface;

        public Snapshot(String dns, String ifaces, String defaultIface) {
            this.dns = dns;
            this.ifaces = ifaces;
            this.defaultIface = defaultIface;
        }
    }

    public static Snapshot capture(Context ctx) {
        ConnectivityManager cm = (ConnectivityManager) ctx.getSystemService(Context.CONNECTIVITY_SERVICE);
        if (cm == null) return new Snapshot("", "", "");
        Network active = cm.getActiveNetwork();
        if (active == null) return new Snapshot("", "", "");
        LinkProperties lp = cm.getLinkProperties(active);
        if (lp == null) return new Snapshot("", "", "");

        StringBuilder dns = new StringBuilder();
        List<InetAddress> servers = lp.getDnsServers();
        for (InetAddress a : servers) {
            String host = a.getHostAddress();
            if (host != null && !host.isEmpty()) {
                if (dns.length() > 0) dns.append(';');
                dns.append(host);
            }
        }

        String iface = lp.getInterfaceName() != null ? lp.getInterfaceName() : "";
        StringBuilder ifaces = new StringBuilder();
        if (!iface.isEmpty()) {
            for (LinkAddress la : lp.getLinkAddresses()) {
                InetAddress addr = la.getAddress();
                if (addr != null && addr.getHostAddress() != null) {
                    if (ifaces.length() > 0) ifaces.append(';');
                    ifaces.append(iface).append('=').append(addr.getHostAddress()).append('/').append(la.getPrefixLength());
                }
            }
        }
        return new Snapshot(dns.toString(), ifaces.toString(), iface);
    }

    public static void pushUpdate(final Context ctx) {
        new Thread(() -> {
            try {
                Snapshot s = capture(ctx);
                String json = "{\"dns\":\"" + esc(s.dns) + "\",\"ifaces\":\"" + esc(s.ifaces) + "\",\"default_iface\":\"" + esc(s.defaultIface) + "\"}";
                HttpURLConnection conn = (HttpURLConnection) new URL("http://127.0.0.1:18790/network").openConnection();
                conn.setRequestMethod("POST");
                conn.setConnectTimeout(3000);
                conn.setReadTimeout(3000);
                conn.setDoOutput(true);
                conn.setRequestProperty("Content-Type", "application/json");
                try (OutputStream os = conn.getOutputStream()) {
                    os.write(json.getBytes(StandardCharsets.UTF_8));
                }
                conn.getResponseCode();
                conn.disconnect();
            } catch (Exception ignored) {
            }
        }).start();
    }

    private static String esc(String s) {
        return s.replace("\\", "\\\\").replace("\"", "\\\"");
    }
}
