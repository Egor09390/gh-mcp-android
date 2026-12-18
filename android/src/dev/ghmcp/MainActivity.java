package dev.ghmcp;

import android.app.Activity;
import android.content.BroadcastReceiver;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.SharedPreferences;
import android.graphics.Color;
import android.graphics.Typeface;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.text.InputType;
import android.view.View;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

public class MainActivity extends Activity {
    private TextView statusView;
    private TextView urlView;
    private TextView logsView;
    private Button actionLinkBtn;
    private EditText ghTokenInput;
    private EditText hostnameInput;
    private EditText tsAuthKeyInput;
    private EditText secretInput;

    private final BroadcastReceiver stateReceiver = new BroadcastReceiver() {
        @Override
        public void onReceive(Context context, Intent intent) {
            refreshUI();
        }
    };

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);

        SharedPreferences prefs = getSharedPreferences(McpService.PREFS, MODE_PRIVATE);
        String secret = McpService.ensureSecret(prefs);

        ScrollView scroll = new ScrollView(this);
        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        int pad = dp(16);
        root.setPadding(pad, pad, pad, pad);
        scroll.addView(root);

        TextView title = new TextView(this);
        title.setText("GH MCP Server (Tailscale tsnet)");
        title.setTextSize(20);
        title.setTextColor(Color.WHITE);
        title.setTypeface(null, Typeface.BOLD);
        root.addView(title);

        statusView = new TextView(this);
        statusView.setTextSize(14);
        statusView.setTextColor(0xFF90CAF9);
        statusView.setPadding(0, dp(8), 0, dp(4));
        root.addView(statusView);

        urlView = new TextView(this);
        urlView.setTextSize(13);
        urlView.setTextColor(0xFFA5D6A7);
        urlView.setTextIsSelectable(true);
        root.addView(urlView);

        actionLinkBtn = new Button(this);
        actionLinkBtn.setVisibility(View.GONE);
        actionLinkBtn.setOnClickListener(v -> {
            String u = !McpService.loginUrl.isEmpty() ? McpService.loginUrl : McpService.funnelHelpUrl;
            if (!u.isEmpty()) {
                startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(u)));
            }
        });
        root.addView(actionLinkBtn);

        ghTokenInput = addField(root, "GitHub Token (PAT: repo, workflow, codespace)", prefs.getString(McpService.KEY_GH_TOKEN, ""), true);
        hostnameInput = addField(root, "Tailscale Hostname", prefs.getString(McpService.KEY_HOSTNAME, "gh-mcp"), false);
        tsAuthKeyInput = addField(root, "Tailscale AuthKey (optional, leave empty for browser login)", prefs.getString(McpService.KEY_TS_AUTHKEY, ""), true);
        secretInput = addField(root, "MCP URL Secret", secret, false);

        LinearLayout row1 = new LinearLayout(this);
        row1.setOrientation(LinearLayout.HORIZONTAL);
        Button startBtn = new Button(this);
        startBtn.setText("Save & Start");
        startBtn.setOnClickListener(v -> saveAndStart());
        Button stopBtn = new Button(this);
        stopBtn.setText("Stop");
        stopBtn.setOnClickListener(v -> stopServer());
        row1.addView(startBtn, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        row1.addView(stopBtn, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        root.addView(row1);

        LinearLayout row2 = new LinearLayout(this);
        row2.setOrientation(LinearLayout.HORIZONTAL);
        Button copyBtn = new Button(this);
        copyBtn.setText("Copy MCP URL");
        copyBtn.setOnClickListener(v -> copyMcpUrl());
        Button rootBtn = new Button(this);
        rootBtn.setText("Root Keep-Alive");
        rootBtn.setOnClickListener(v -> applyRootKeepAlive());
        row2.addView(copyBtn, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        row2.addView(rootBtn, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        root.addView(row2);

        TextView logHeader = new TextView(this);
        logHeader.setText("Logs:");
        logHeader.setTextColor(0xFFCCCCCC);
        logHeader.setPadding(0, dp(12), 0, dp(4));
        root.addView(logHeader);

        logsView = new TextView(this);
        logsView.setTypeface(Typeface.MONOSPACE);
        logsView.setTextSize(11);
        logsView.setTextColor(0xFFE0E0E0);
        logsView.setBackgroundColor(0xFF1E1E1E);
        logsView.setPadding(dp(8), dp(8), dp(8), dp(8));
        logsView.setTextIsSelectable(true);
        root.addView(logsView);

        setContentView(scroll);

        if (Build.VERSION.SDK_INT >= 33) {
            requestPermissions(new String[]{"android.permission.POST_NOTIFICATIONS"}, 100);
        }
        refreshUI();
    }

    private EditText addField(LinearLayout parent, String label, String value, boolean secret) {
        TextView tv = new TextView(this);
        tv.setText(label);
        tv.setTextColor(0xFFBDBDBD);
        tv.setTextSize(12);
        tv.setPadding(0, dp(8), 0, dp(2));
        parent.addView(tv);

        EditText et = new EditText(this);
        et.setText(value);
        et.setTextColor(Color.WHITE);
        et.setSingleLine(true);
        if (secret) {
            et.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        }
        parent.addView(et);
        return et;
    }

    private void saveAndStart() {
        getSharedPreferences(McpService.PREFS, MODE_PRIVATE).edit()
                .putString(McpService.KEY_GH_TOKEN, ghTokenInput.getText().toString().trim())
                .putString(McpService.KEY_HOSTNAME, hostnameInput.getText().toString().trim())
                .putString(McpService.KEY_TS_AUTHKEY, tsAuthKeyInput.getText().toString().trim())
                .putString(McpService.KEY_MCP_SECRET, secretInput.getText().toString().trim())
                .apply();
        Intent stop = new Intent(this, McpService.class);
        stop.setAction(McpService.ACTION_STOP);
        stopService(stop);

        Intent svc = new Intent(this, McpService.class);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            startForegroundService(svc);
        } else {
            startService(svc);
        }
        Toast.makeText(this, "Started", Toast.LENGTH_SHORT).show();
        refreshUI();
    }

    private void stopServer() {
        Intent svc = new Intent(this, McpService.class);
        svc.setAction(McpService.ACTION_STOP);
        startService(svc);
        Toast.makeText(this, "Stopping...", Toast.LENGTH_SHORT).show();
    }

    private void copyMcpUrl() {
        if (McpService.mcpUrl.isEmpty()) {
            Toast.makeText(this, "MCP URL not ready yet", Toast.LENGTH_SHORT).show();
            return;
        }
        ClipboardManager cm = (ClipboardManager) getSystemService(CLIPBOARD_SERVICE);
        if (cm != null) {
            cm.setPrimaryClip(ClipData.newPlainText("MCP URL", McpService.mcpUrl));
            Toast.makeText(this, "Copied MCP URL", Toast.LENGTH_SHORT).show();
        }
    }

    private void applyRootKeepAlive() {
        String pkg = getPackageName();
        String cmd = "dumpsys deviceidle whitelist +" + pkg
                + " && cmd appops set " + pkg + " RUN_IN_BACKGROUND allow"
                + " && cmd appops set " + pkg + " RUN_ANY_IN_BACKGROUND allow"
                + " && device_config set_sync_disabled_for_tests persistent"
                + " && device_config put activity_manager max_phantom_processes 2147483647";
        new Thread(() -> {
            try {
                Process p = Runtime.getRuntime().exec(new String[]{"su", "-c", cmd});
                int code = p.waitFor();
                McpService.appendLog("[root] keep-alive exit=" + code);
                runOnUiThread(() -> {
                    Toast.makeText(this, code == 0 ? "Root keep-alive applied" : "Root failed (" + code + ")", Toast.LENGTH_SHORT).show();
                    refreshUI();
                });
            } catch (Exception e) {
                McpService.appendLog("[root] error: " + e.getMessage());
                runOnUiThread(() -> {
                    Toast.makeText(this, "Root error: " + e.getMessage(), Toast.LENGTH_SHORT).show();
                    refreshUI();
                });
            }
        }).start();
    }

    private void refreshUI() {
        statusView.setText("Status: " + McpService.statusText);
        urlView.setText(McpService.mcpUrl.isEmpty() ? "" : ("MCP URL: " + McpService.mcpUrl));
        if (!McpService.loginUrl.isEmpty()) {
            actionLinkBtn.setText("Open Tailscale Login");
            actionLinkBtn.setVisibility(View.VISIBLE);
        } else if (!McpService.funnelHelpUrl.isEmpty()) {
            actionLinkBtn.setText("Enable Funnel in Tailscale Admin");
            actionLinkBtn.setVisibility(View.VISIBLE);
        } else {
            actionLinkBtn.setVisibility(View.GONE);
        }
        logsView.setText(McpService.getLogsText());
    }

    @Override
    protected void onResume() {
        super.onResume();
        IntentFilter f = new IntentFilter(McpService.ACTION_STATE);
        if (Build.VERSION.SDK_INT >= 33) {
            registerReceiver(stateReceiver, f, Context.RECEIVER_NOT_EXPORTED);
        } else {
            registerReceiver(stateReceiver, f);
        }
        refreshUI();
    }

    @Override
    protected void onPause() {
        try {
            unregisterReceiver(stateReceiver);
        } catch (Exception ignored) {
        }
        super.onPause();
    }

    private int dp(int v) {
        return Math.round(v * getResources().getDisplayMetrics().density);
    }
}
