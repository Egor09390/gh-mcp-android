package io.egor.ghmcp;

import android.Manifest;
import android.app.Activity;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.graphics.Insets;
import android.graphics.Typeface;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.InputType;
import android.view.View;
import android.view.Window;
import android.view.WindowInsets;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

public class MainActivity extends Activity {
    private EditText etGhToken, etSecret, etHostname, etAuthKey;
    private CheckBox cbAutoStart, cbPauseLogs;
    private TextView tvStatus, tvUrl, tvLogs;
    private Button btnAction, btnCopy;
    private long lastLogVersion = -1;
    private String lastStatus = "";
    private String lastUrl = "";

    private final Handler handler = new Handler(Looper.getMainLooper());
    private final Runnable poller = new Runnable() {
        @Override
        public void run() {
            refreshUi();
            handler.postDelayed(this, 1200);
        }
    };

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        requestWindowFeature(Window.FEATURE_NO_TITLE);

        if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 1);
        }

        ScrollView scroll = new ScrollView(this);
        scroll.setBackgroundColor(Color.parseColor("#111318"));
        scroll.setFillViewport(true);

        final int basePad = dp(16);
        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setPadding(basePad, basePad, basePad, basePad);
        scroll.addView(root);

        if (Build.VERSION.SDK_INT >= 30) {
            scroll.setOnApplyWindowInsetsListener((v, insets) -> {
                Insets bars = insets.getInsets(WindowInsets.Type.systemBars() | WindowInsets.Type.ime());
                root.setPadding(basePad + bars.left, basePad + bars.top, basePad + bars.right, basePad + bars.bottom);
                return insets;
            });
        }

        TextView title = label("GH MCP v1.0.3 (tsnet Funnel)", 18, true, "#FFFFFF");
        root.addView(title);

        tvStatus = label("Status: Stopped", 14, true, "#93C5FD");
        root.addView(tvStatus);

        tvUrl = label("MCP URL: (not ready)", 13, false, "#86EFAC");
        tvUrl.setTextIsSelectable(true);
        root.addView(tvUrl);

        btnAction = button("Open Tailscale Login", "#2563EB");
        btnAction.setVisibility(View.GONE);
        btnAction.setOnClickListener(v -> {
            if (!McpService.actionUrl.isEmpty()) {
                startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(McpService.actionUrl)));
            }
        });
        root.addView(btnAction);

        btnCopy = button("Copy MCP URL", "#059669");
        btnCopy.setOnClickListener(v -> {
            if (McpService.mcpUrl.isEmpty()) {
                toast("URL not ready yet");
                return;
            }
            copyText("MCP URL", McpService.mcpUrl);
            toast("Copied MCP URL");
        });
        root.addView(btnCopy);

        root.addView(label("GitHub Token (GH_TOKEN):", 13, true, "#D1D5DB"));
        etGhToken = input(Prefs.getGhToken(this), "ghp_... or github_pat_...", true);
        root.addView(etGhToken);

        root.addView(label("MCP Secret (path / Bearer):", 13, true, "#D1D5DB"));
        etSecret = input(Prefs.getMcpSecret(this), "auto-generated", false);
        root.addView(etSecret);

        root.addView(label("Tailscale Hostname:", 13, true, "#D1D5DB"));
        etHostname = input(Prefs.getHostname(this), "gh-mcp", false);
        root.addView(etHostname);

        root.addView(label("Tailscale Auth Key (optional, leave empty for browser login):", 13, true, "#D1D5DB"));
        etAuthKey = input(Prefs.getTsAuthKey(this), "tskey-auth-... (optional)", true);
        root.addView(etAuthKey);

        cbAutoStart = new CheckBox(this);
        cbAutoStart.setText("Auto-start on boot");
        cbAutoStart.setTextColor(Color.parseColor("#E5E7EB"));
        cbAutoStart.setChecked(Prefs.isAutoStart(this));
        root.addView(cbAutoStart);

        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        Button btnStart = button("Save & Start", "#16A34A");
        btnStart.setLayoutParams(new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
        btnStart.setOnClickListener(v -> {
            Prefs.save(this, etGhToken.getText().toString(), etSecret.getText().toString(),
                etHostname.getText().toString(), etAuthKey.getText().toString(), cbAutoStart.isChecked());
            startForegroundService(new Intent(this, McpService.class));
            toast("Started");
        });
        Button btnStop = button("Stop", "#DC2626");
        btnStop.setLayoutParams(new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
        btnStop.setOnClickListener(v -> {
            Intent i = new Intent(this, McpService.class);
            i.setAction(McpService.ACTION_STOP);
            startService(i);
            toast("Stopped");
        });
        row.addView(btnStart);
        row.addView(btnStop);
        root.addView(row);

        Button btnRoot = button("Root: Anti-Kill (One UI 9 / S23)", "#7C3AED");
        btnRoot.setOnClickListener(v -> applyRootAntiKill());
        root.addView(btnRoot);

        LinearLayout logBar = new LinearLayout(this);
        logBar.setOrientation(LinearLayout.HORIZONTAL);
        Button btnCopyLogs = button("Copy Logs", "#374151");
        btnCopyLogs.setLayoutParams(new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
        btnCopyLogs.setOnClickListener(v -> {
            copyText("GH MCP Logs", McpService.getLogs());
            toast("Logs copied");
        });
        Button btnClearLogs = button("Clear", "#4B5563");
        btnClearLogs.setLayoutParams(new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 0.5f));
        btnClearLogs.setOnClickListener(v -> {
            McpService.clearLogs();
            lastLogVersion = -1;
            refreshUi();
        });
        logBar.addView(btnCopyLogs);
        logBar.addView(btnClearLogs);
        root.addView(logBar);

        cbPauseLogs = new CheckBox(this);
        cbPauseLogs.setText("Pause log refresh (for scrolling/selection)");
        cbPauseLogs.setTextColor(Color.parseColor("#9CA3AF"));
        root.addView(cbPauseLogs);

        tvLogs = new TextView(this);
        tvLogs.setTextColor(Color.parseColor("#CBD5E1"));
        tvLogs.setBackgroundColor(Color.parseColor("#0B0D10"));
        tvLogs.setTypeface(Typeface.MONOSPACE);
        tvLogs.setTextSize(11);
        tvLogs.setPadding(dp(8), dp(8), dp(8), dp(8));
        tvLogs.setTextIsSelectable(true);
        root.addView(tvLogs);

        setContentView(scroll);
    }

    private void copyText(String label, String text) {
        ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
        if (cm != null) cm.setPrimaryClip(ClipData.newPlainText(label, text));
    }

    private void applyRootAntiKill() {
        new Thread(() -> {
            String pkg = getPackageName();
            String cmd = "dumpsys deviceidle whitelist +" + pkg
                + " && cmd appops set " + pkg + " RUN_ANY_IN_BACKGROUND allow"
                + " && cmd appops set " + pkg + " RUN_IN_BACKGROUND allow"
                + " && device_config set_sync_disabled_for_tests persistent"
                + " && device_config put activity_manager max_phantom_processes 2147483647"
                + " && settings put global settings_enable_monitor_phantom_procs false";
            try {
                Process p = Runtime.getRuntime().exec(new String[]{"su", "-c", cmd});
                int code = p.waitFor();
                McpService.addLog("[root] anti-kill exit=" + code);
                runOnUiThread(() -> toast(code == 0 ? "Root anti-kill applied" : "Root failed (code " + code + ")"));
            } catch (Exception e) {
                McpService.addLog("[root] error: " + e.getMessage());
                runOnUiThread(() -> toast("Root error: " + e.getMessage()));
            }
        }).start();
    }

    private void refreshUi() {
        if (!lastStatus.equals(McpService.statusText)) {
            lastStatus = McpService.statusText;
            tvStatus.setText("Status: " + lastStatus);
        }
        String u = McpService.mcpUrl.isEmpty() ? "(not ready)" : McpService.mcpUrl;
        if (!lastUrl.equals(u)) {
            lastUrl = u;
            tvUrl.setText("MCP URL: " + lastUrl);
        }
        if (!McpService.actionUrl.isEmpty()) {
            btnAction.setText(McpService.actionLabel.isEmpty() ? "Open URL" : McpService.actionLabel);
            btnAction.setVisibility(View.VISIBLE);
        } else {
            btnAction.setVisibility(View.GONE);
        }
        long ver = McpService.logVersion;
        if (!cbPauseLogs.isChecked() && ver != lastLogVersion) {
            lastLogVersion = ver;
            tvLogs.setText(McpService.getLogs());
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        handler.post(poller);
    }

    @Override
    protected void onPause() {
        handler.removeCallbacks(poller);
        super.onPause();
    }

    private int dp(int v) {
        return Math.round(v * getResources().getDisplayMetrics().density);
    }

    private TextView label(String text, int sp, boolean bold, String hex) {
        TextView tv = new TextView(this);
        tv.setText(text);
        tv.setTextSize(sp);
        tv.setTextColor(Color.parseColor(hex));
        if (bold) tv.setTypeface(Typeface.DEFAULT_BOLD);
        tv.setPadding(0, dp(8), 0, dp(4));
        return tv;
    }

    private EditText input(String val, String hint, boolean secret) {
        EditText et = new EditText(this);
        et.setText(val);
        et.setHint(hint);
        et.setTextColor(Color.WHITE);
        et.setHintTextColor(Color.parseColor("#6B7280"));
        et.setBackgroundColor(Color.parseColor("#1F2937"));
        et.setPadding(dp(10), dp(8), dp(10), dp(8));
        et.setSingleLine(true);
        if (secret) et.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        return et;
    }

    private Button button(String text, String hex) {
        Button b = new Button(this);
        b.setText(text);
        b.setTextColor(Color.WHITE);
        b.setBackgroundColor(Color.parseColor(hex));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.setMargins(0, dp(8), 0, 0);
        b.setLayoutParams(lp);
        return b;
    }

    private void toast(String msg) {
        Toast.makeText(this, msg, Toast.LENGTH_SHORT).show();
    }
}
