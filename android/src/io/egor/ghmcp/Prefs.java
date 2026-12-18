package io.egor.ghmcp;

import android.content.Context;
import android.content.SharedPreferences;
import java.security.SecureRandom;

public final class Prefs {
    private static final String NAME = "gh_mcp_prefs";

    private static SharedPreferences sp(Context ctx) {
        return ctx.getSharedPreferences(NAME, Context.MODE_PRIVATE);
    }

    public static String getGhToken(Context ctx) {
        return sp(ctx).getString("gh_token", "");
    }

    public static String getMcpSecret(Context ctx) {
        String s = sp(ctx).getString("mcp_secret", "");
        if (s.isEmpty()) {
            byte[] b = new byte[12];
            new SecureRandom().nextBytes(b);
            StringBuilder sb = new StringBuilder();
            for (byte x : b) sb.append(String.format("%02x", x));
            s = sb.toString();
            sp(ctx).edit().putString("mcp_secret", s).apply();
        }
        return s;
    }

    public static String getHostname(Context ctx) {
        String h = sp(ctx).getString("ts_hostname", "gh-mcp");
        return h.isEmpty() ? "gh-mcp" : h;
    }

    public static String getTsAuthKey(Context ctx) {
        return sp(ctx).getString("ts_authkey", "");
    }

    public static boolean isAutoStart(Context ctx) {
        return sp(ctx).getBoolean("auto_start", false);
    }

    public static void save(Context ctx, String ghToken, String secret, String hostname, String authKey, boolean autoStart) {
        sp(ctx).edit()
            .putString("gh_token", ghToken.trim())
            .putString("mcp_secret", secret.trim())
            .putString("ts_hostname", hostname.trim().isEmpty() ? "gh-mcp" : hostname.trim())
            .putString("ts_authkey", authKey.trim())
            .putBoolean("auto_start", autoStart)
            .apply();
    }
}
