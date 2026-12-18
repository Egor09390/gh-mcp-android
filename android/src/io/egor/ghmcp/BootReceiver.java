package io.egor.ghmcp;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

public class BootReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
        if (Intent.ACTION_BOOT_COMPLETED.equals(intent.getAction()) && Prefs.isAutoStart(context)) {
            context.startForegroundService(new Intent(context, McpService.class));
        }
    }
}
