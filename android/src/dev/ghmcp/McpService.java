package dev.ghmcp;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.ServiceInfo;
import android.net.ConnectivityManager;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;

import java.io.BufferedReader;
import java.io.File;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.InetAddress;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;

public class McpService extends Service {
    public static final String PREFS = "ghmcp_prefs";
    public static final String KEY_GH_TOKEN = "gh_token";
    public static final String KEY_HOSTNAME = "ts_hostname";
    public static final String KEY_TS_AUTHKEY = "ts_authkey";
    public static final String KEY_MCP_SECRET = "mcp_secret";
    public static final String KEY_AUTOSTART = "autostart";
    public static final String ACTION_STOP = "dev.ghmcp.STOP";
    public static final String ACTION_STATE = "dev.ghmcp.STATE";

    private static final String CHANNEL_ID = "ghmcp_channel";
    private static final int NOTIF_ID = 1001;

    public static volatile boolean running = false;
    public static volatile String statusText = "Stopped";
    public static volatile String mcpUrl = "";
    public static volatile String loginUrl = "";
    public static volatile String funnelHelpUrl = "";
    private static final ArrayDeque<String> LOGS = new ArrayDeque<>();

    private volatile boolean stopRequested = false;
    private Process proc;
    private Thread runnerThread;
    private PowerManager.WakeLock wakeLock;
    private ConnectivityManager.NetworkCallback netCallback;

    public static synchronized void appendLog(String line) {
        if (LOGS.size() >= 150) {
            LOGS.removeFirst();
        }
        LOGS.addLast(line);
    }

    public static synchronized String getLogsText() {
        StringBuilder sb = new StringBuilder();
        for (String s : LOGS) {
            sb.append(s).append('\n');
        }
        return sb.toString();
    }

    public static String ensureSecret(SharedPreferences prefs) {
        String s = prefs.getString(KEY_MCP_SECRET, "");
        if (s != null && !s.trim().isEmpty()) {
            return s.trim();
        }
        byte[] buf = new byte[12];
        new SecureRandom().nextBytes(buf);
        StringBuilder hex = new StringBuilder();
        for (byte b : buf) {
            hex.append(String.format("%02x", b));
        }
        String secret = hex.toString();
        prefs.edit().putString(KEY_MCP_SECRET, secret).apply();
        return secret;
    }

    @Override
    public void onCreate() {
        super.onCreate();
        createChannel();
        PowerManager pm = (PowerManager) getSystemService(POWER_SERVICE);
        if (pm != null) {
            wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "ghmcp:server");
            wakeLock.setReferenceCounted(false);
        }
        registerNetworkCallback();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (intent != null && ACTION_STOP.equals(intent.getAction())) {
            stopRequested = true;
            getSharedPreferences(PREFS, MODE_PRIVATE).edit().putBoolean(KEY_AUTOSTART, false).apply();
            stopProcess();
            running = false;
            statusText = "Stopped";
            broadcastState();
            stopForeground(true);
            stopSelf();
            return START_NOT_STICKY;
        }

        stopRequested = false;
        getSharedPreferences(PREFS, MODE_PRIVATE).edit().putBoolean(KEY_AUTOSTART, true).apply();
        startForegroundCompat("Starting Tailscale tsnet...");
        if (wakeLock != null && !wakeLock.isHeld()) {
            wakeLock.acquire();
        }

        if (runnerThread == null || !runnerThread.isAlive()) {
            running = true;
            statusText = "Starting...";
            loginUrl = "";
            funnelHelpUrl = "";
            broadcastState();
            runnerThread = new Thread(this::superviseLoop, "ghmcp-runner");
            runnerThread.start();
        }
        return START_STICKY;
    }

    private void superviseLoop() {
        int backoffMs = 3000;
        while (!stopRequested) {
            try {
                runServerOnce();
            } catch (Exception e) {
                appendLog("[service] error: " + e.getMessage());
            }
            if (stopRequested) {
                break;
            }
            statusText = "Restarting in " + (backoffMs / 1000) + "s...";
            updateNotification(statusText);
            broadcastState();
            try {
                Thread.sleep(backoffMs);
            } catch (InterruptedException ignored) {
                break;
            }
            backoffMs = Math.min(backoffMs * 2, 15000);
        }
        running = false;
        statusText = "Stopped";
        broadcastState();
    }

    private void runServerOnce() throws Exception {
        SharedPreferences prefs = getSharedPreferences(PREFS, MODE_PRIVATE);
        String ghToken = prefs.getString(KEY_GH_TOKEN, "").trim();
        String hostname = prefs.getString(KEY_HOSTNAME, "gh-mcp").trim();
        if (hostname.isEmpty()) hostname = "gh-mcp";
        String tsAuthKey = prefs.getString(KEY_TS_AUTHKEY, "").trim();
        String mcpSecret = ensureSecret(prefs);

        String nativeDir = getApplicationInfo().nativeLibraryDir;
        File serverBin = new File(nativeDir, "libghmcp.so");
        File ghBin = new File(nativeDir, "libgh.so");
        File stateDir = new File(getFilesDir(), "tsnet-state");
        File homeDir = new File(getFilesDir(), "home");
        stateDir.mkdirs();
        homeDir.mkdirs();

        if (!serverBin.exists()) {
            appendLog("[service] missing " + serverBin.getAbsolutePath());
            statusText = "Missing libghmcp.so";
            broadcastState();
            return;
        }

        NetSnapshot snap = collectNetworkSnapshot();
        ProcessBuilder pb = new ProcessBuilder(serverBin.getAbsolutePath());
        pb.redirectErrorStream(true);
        Map<String, String> env = pb.environment();
        env.put("TS_STATE_DIR", stateDir.getAbsolutePath());
        env.put("APP_HOME_DIR", homeDir.getAbsolutePath());
        env.put("TS_HOSTNAME", hostname);
        env.put("TS_AUTHKEY", tsAuthKey);
        env.put("GH_BIN", ghBin.getAbsolutePath());
        env.put("GH_TOKEN", ghToken);
        env.put("MCP_SECRET", mcpSecret);
        env.put("ANDROID_DNS", snap.dns);
        env.put("ANDROID_IFACES", snap.ifaces);
        env.put("ANDROID_DEFAULT_IFACE", snap.defaultIface);
        env.put("CONTROL_ADDR", "127.0.0.1:18790");

        appendLog("[service] starting libghmcp.so (hostname=" + hostname + ")");
        Process p = pb.start();
        proc = p;

        try (BufferedReader br = new BufferedReader(new InputStreamReader(p.getInputStream(), StandardCharsets.UTF_8))) {
            String line;
            while ((line = br.readLine()) != null) {
                if (line.startsWith("@EVENT ")) {
                    handleEvent(line.substring(7).trim());
                } else {
                    appendLog(line);
                    broadcastState();
                }
            }
        }
        int code = p.waitFor();
        appendLog("[service] process exited with code " + code);
    }

    private void handleEvent(String ev) {
        appendLog("[event] " + ev);
        if (ev.startsWith("TS_LOGIN_URL=")) {
            loginUrl = ev.substring("TS_LOGIN_URL=".length()).trim();
            statusText = "Tailscale login required (tap Login button)";
        } else if (ev.startsWith("MCP_URL=")) {
            mcpUrl = ev.substring("MCP_URL=".length()).trim();
            loginUrl = "";
            statusText = "Connected, starting Funnel...";
        } else if (ev.startsWith("FUNNEL_HELP_URL=")) {
            funnelHelpUrl = ev.substring("FUNNEL_HELP_URL=".length()).trim();
            statusText = "Enable Funnel in Tailscale Admin (tap Help URL)";
        } else if (ev.startsWith("FUNNEL_LISTENING")) {
            funnelHelpUrl = "";
            statusText = "Funnel active, issuing TLS cert...";
        } else if (ev.startsWith("READY=")) {
            statusText = "READY: " + mcpUrl;
        } else if (ev.startsWith("FUNNEL_ERROR=")) {
            statusText = "Funnel: " + ev.substring("FUNNEL_ERROR=".length());
        } else if (ev.startsWith("TS_START_ERROR=")) {
            statusText = "TS error: " + ev.substring("TS_START_ERROR=".length());
        }
        updateNotification(statusText);
        broadcastState();
    }

    private void stopProcess() {
        Process p = proc;
        proc = null;
        if (p != null) {
            p.destroy();
        }
    }

    private static class NetSnapshot {
        String dns = "";
        String ifaces = "";
        String defaultIface = "";
    }

    private NetSnapshot collectNetworkSnapshot() {
        NetSnapshot s = new NetSnapshot();
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm == null) return s;
            Network active = cm.getActiveNetwork();
            if (active == null) return s;
            LinkProperties lp = cm.getLinkProperties(active);
            if (lp == null) return s;
            List<String> dnsList = new ArrayList<>();
            for (InetAddress a : lp.getDnsServers()) {
                if (a != null && a.getHostAddress() != null) {
                    dnsList.add(a.getHostAddress());
                }
            }
            s.dns = String.join(",", dnsList);
            String ifName = lp.getInterfaceName();
            if (ifName != null && !ifName.isEmpty()) {
                s.defaultIface = ifName;
                List<String> addrs = new ArrayList<>();
                for (LinkAddress la : lp.getLinkAddresses()) {
                    if (la != null && la.getAddress() != null) {
                        addrs.add(ifName + "=" + la.getAddress().getHostAddress() + "/" + la.getPrefixLength());
                    }
                }
                s.ifaces = String.join(";", addrs);
            }
        } catch (Exception ignored) {
        }
        return s;
    }

    private void notifyNetworkChange() {
        if (!running) return;
        new Thread(() -> {
            try {
                NetSnapshot s = collectNetworkSnapshot();
                String payload = "{\"dns\":\"" + esc(s.dns) + "\",\"ifaces\":\"" + esc(s.ifaces) + "\",\"default_iface\":\"" + esc(s.defaultIface) + "\"}";
                HttpURLConnection conn = (HttpURLConnection) new URL("http://127.0.0.1:18790/network").openConnection();
                conn.setRequestMethod("POST");
                conn.setConnectTimeout(2000);
                conn.setReadTimeout(2000);
                conn.setDoOutput(true);
                conn.setRequestProperty("Content-Type", "application/json");
                try (OutputStream os = conn.getOutputStream()) {
                    os.write(payload.getBytes(StandardCharsets.UTF_8));
                }
                conn.getResponseCode();
                conn.disconnect();
            } catch (Exception ignored) {
            }
        }, "ghmcp-net").start();
    }

    private static String esc(String s) {
        return s == null ? "" : s.replace("\\", "\\\\").replace("\"", "\\\"");
    }

    private void registerNetworkCallback() {
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm == null) return;
            netCallback = new ConnectivityManager.NetworkCallback() {
                @Override
                public void onAvailable(Network network) {
                    notifyNetworkChange();
                }

                @Override
                public void onLinkPropertiesChanged(Network network, LinkProperties linkProperties) {
                    notifyNetworkChange();
                }
            };
            cm.registerDefaultNetworkCallback(netCallback);
        } catch (Exception ignored) {
        }
    }

    private void createChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            NotificationChannel ch = new NotificationChannel(CHANNEL_ID, "GH MCP Server", NotificationManager.IMPORTANCE_LOW);
            NotificationManager nm = getSystemService(NotificationManager.class);
            if (nm != null) nm.createNotificationChannel(ch);
        }
    }

    private Notification buildNotification(String text) {
        Intent open = new Intent(this, MainActivity.class);
        PendingIntent pi = PendingIntent.getActivity(this, 0, open, PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
        Notification.Builder b = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
                ? new Notification.Builder(this, CHANNEL_ID)
                : new Notification.Builder(this);
        return b.setContentTitle("GH MCP (tsnet)")
                .setContentText(text)
                .setSmallIcon(android.R.drawable.stat_sys_upload_done)
                .setOngoing(true)
                .setContentIntent(pi)
                .build();
    }

    private void startForegroundCompat(String text) {
        Notification n = buildNotification(text);
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(NOTIF_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        } else {
            startForeground(NOTIF_ID, n);
        }
    }

    private void updateNotification(String text) {
        NotificationManager nm = (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
        if (nm != null) nm.notify(NOTIF_ID, buildNotification(text));
    }

    private void broadcastState() {
        Intent i = new Intent(ACTION_STATE);
        i.setPackage(getPackageName());
        sendBroadcast(i);
    }

    @Override
    public void onDestroy() {
        stopRequested = true;
        stopProcess();
        if (wakeLock != null && wakeLock.isHeld()) {
            wakeLock.release();
        }
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm != null && netCallback != null) {
                cm.unregisterNetworkCallback(netCallback);
            }
        } catch (Exception ignored) {
        }
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }
}
