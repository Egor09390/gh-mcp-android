package io.egor.ghmcp;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.net.ConnectivityManager;
import android.net.Network;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;
import java.io.BufferedReader;
import java.io.File;
import java.io.InputStreamReader;
import java.util.ArrayDeque;
import java.util.Map;

public class McpService extends Service {
    public static final String ACTION_STOP = "io.egor.ghmcp.STOP";
    private static final String CHANNEL_ID = "gh_mcp_channel";
    private static final int NOTIF_ID = 101;

    public static volatile boolean running = false;
    public static volatile String statusText = "Stopped";
    public static volatile String mcpUrl = "";
    public static volatile String actionUrl = "";
    public static volatile String actionLabel = "";
    public static volatile long logVersion = 0;

    private static final ArrayDeque<String> LOGS = new ArrayDeque<>();

    private volatile boolean stopRequested = false;
    private Process proc;
    private Thread runnerThread;
    private PowerManager.WakeLock wakeLock;
    private ConnectivityManager.NetworkCallback netCallback;

    public static synchronized void addLog(String line) {
        if (LOGS.size() > 250) LOGS.removeFirst();
        LOGS.addLast(line);
        logVersion++;
    }

    public static synchronized void clearLogs() {
        LOGS.clear();
        logVersion++;
    }

    public static synchronized String getLogs() {
        StringBuilder sb = new StringBuilder();
        for (String l : LOGS) sb.append(l).append('\n');
        return sb.toString();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (intent != null && ACTION_STOP.equals(intent.getAction())) {
            stopServer();
            stopSelf();
            return START_NOT_STICKY;
        }
        createChannel();
        Notification n = buildNotification("Starting GH MCP...");
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(NOTIF_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        } else {
            startForeground(NOTIF_ID, n);
        }

        if (!running) {
            startServer();
        }
        return START_STICKY;
    }

    private void startServer() {
        stopRequested = false;
        running = true;
        statusText = "Starting tsnet...";
        actionUrl = "";
        actionLabel = "";
        acquireWakeLock();
        registerNetworkCallback();

        runnerThread = new Thread(this::runLoop, "ghmcp-runner");
        runnerThread.start();
    }

    private void runLoop() {
        int backoffMs = 2000;
        while (!stopRequested) {
            try {
                String libDir = getApplicationInfo().nativeLibraryDir;
                File serverBin = new File(libDir, "libghmcp.so");
                File ghBin = new File(libDir, "libgh.so");
                File stateDir = new File(getFilesDir(), "tsnet-state");
                File homeDir = new File(getFilesDir(), "home");
                stateDir.mkdirs();
                homeDir.mkdirs();

                NetHelper.Snapshot net = NetHelper.capture(this);

                ProcessBuilder pb = new ProcessBuilder(serverBin.getAbsolutePath());
                pb.redirectErrorStream(true);
                Map<String, String> env = pb.environment();
                env.put("TS_STATE_DIR", stateDir.getAbsolutePath());
                env.put("APP_HOME_DIR", homeDir.getAbsolutePath());
                env.put("TS_HOSTNAME", Prefs.getHostname(this));
                env.put("TS_AUTHKEY", Prefs.getTsAuthKey(this));
                env.put("GH_BIN", ghBin.getAbsolutePath());
                env.put("GH_TOKEN", Prefs.getGhToken(this));
                env.put("MCP_SECRET", Prefs.getMcpSecret(this));
                env.put("ANDROID_DNS", net.dns);
                env.put("ANDROID_IFACES", net.ifaces);
                env.put("ANDROID_DEFAULT_IFACE", net.defaultIface);

                addLog("[svc] launching " + serverBin.getName());
                proc = pb.start();
                backoffMs = 2000;

                try (BufferedReader br = new BufferedReader(new InputStreamReader(proc.getInputStream()))) {
                    String line;
                    while ((line = br.readLine()) != null) {
                        handleLine(line);
                    }
                }
                int code = proc.waitFor();
                addLog("[svc] exited code=" + code);
            } catch (Exception e) {
                addLog("[svc] error: " + e.getMessage());
            }
            if (!stopRequested) {
                statusText = "Reconnecting...";
                updateNotification(statusText);
                try {
                    Thread.sleep(backoffMs);
                } catch (InterruptedException ignored) {
                    break;
                }
                backoffMs = Math.min(backoffMs * 2, 30000);
            }
        }
        running = false;
        statusText = "Stopped";
    }

    private void handleLine(String line) {
        if (line.startsWith("@EVENT ")) {
            String ev = line.substring(7).trim();
            addLog("[ev] " + ev);
            if (ev.startsWith("TS_LOGIN_URL=")) {
                actionUrl = ev.substring("TS_LOGIN_URL=".length());
                actionLabel = "Open Tailscale Login";
                statusText = "Tap 'Open Tailscale Login' to sign in";
                updateNotification("Login required: open app");
            } else if (ev.startsWith("FUNNEL_HELP_URL=")) {
                actionUrl = ev.substring("FUNNEL_HELP_URL=".length());
                actionLabel = "Enable Tailscale Funnel";
                statusText = "Enable Funnel in Tailscale console";
                updateNotification("Enable Funnel in Tailscale");
            } else if (ev.startsWith("MCP_URL=")) {
                mcpUrl = ev.substring("MCP_URL=".length());
                actionUrl = "";
                actionLabel = "";
                statusText = "Tunnel up, provisioning TLS cert...";
                updateNotification("MCP up (cert provisioning)");
            } else if (ev.startsWith("READY=")) {
                statusText = "READY (Funnel + TLS active)";
                updateNotification("READY: " + Prefs.getHostname(this));
            } else if (ev.startsWith("FUNNEL_ERROR=")) {
                statusText = "Funnel: " + ev.substring("FUNNEL_ERROR=".length());
            } else if (ev.startsWith("CERT_ERROR=")) {
                statusText = "Cert retry: " + ev.substring("CERT_ERROR=".length());
            }
        } else {
            addLog(line);
        }
    }

    private void stopServer() {
        stopRequested = true;
        running = false;
        statusText = "Stopped";
        if (proc != null) {
            proc.destroy();
            proc = null;
        }
        unregisterNetworkCallback();
        releaseWakeLock();
    }

    @Override
    public void onDestroy() {
        stopServer();
        super.onDestroy();
    }

    private void acquireWakeLock() {
        try {
            PowerManager pm = (PowerManager) getSystemService(Context.POWER_SERVICE);
            if (pm != null && wakeLock == null) {
                wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "ghmcp:tunnel");
                wakeLock.acquire();
            }
        } catch (Exception ignored) {
        }
    }

    private void releaseWakeLock() {
        try {
            if (wakeLock != null && wakeLock.isHeld()) wakeLock.release();
            wakeLock = null;
        } catch (Exception ignored) {
        }
    }

    private void registerNetworkCallback() {
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm == null) return;
            netCallback = new ConnectivityManager.NetworkCallback() {
                @Override
                public void onAvailable(Network network) {
                    NetHelper.pushUpdate(McpService.this);
                }

                @Override
                public void onLost(Network network) {
                    NetHelper.pushUpdate(McpService.this);
                }
            };
            cm.registerDefaultNetworkCallback(netCallback);
        } catch (Exception ignored) {
        }
    }

    private void unregisterNetworkCallback() {
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm != null && netCallback != null) {
                cm.unregisterNetworkCallback(netCallback);
                netCallback = null;
            }
        } catch (Exception ignored) {
        }
    }

    private void createChannel() {
        NotificationChannel ch = new NotificationChannel(CHANNEL_ID, "GH MCP Server", NotificationManager.IMPORTANCE_LOW);
        NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm != null) nm.createNotificationChannel(ch);
    }

    private Notification buildNotification(String text) {
        Intent open = new Intent(this, MainActivity.class);
        PendingIntent pi = PendingIntent.getActivity(this, 0, open, PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
        return new Notification.Builder(this, CHANNEL_ID)
            .setContentTitle("GH MCP Server")
            .setContentText(text)
            .setSmallIcon(android.R.drawable.stat_sys_upload_done)
            .setContentIntent(pi)
            .setOngoing(true)
            .build();
    }

    private void updateNotification(String text) {
        NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm != null) nm.notify(NOTIF_ID, buildNotification(text));
    }
}
