package com.ayugo.manager;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.util.Log;

/** 升级/开机同步（1.0.129 起）：开机二进制跟着升级走，不用等用户打开 App。
 *  MY_PACKAGE_REPLACED：升级完成即跑一次同步门；BOOT_COMPLETED：开机时再跑
 *  一次兜底。同步逻辑复用 MainActivity.syncBootBinary（版本 + SHA256 门，
 *  已同步就零开销返回；开机脚本不存在=自启关着时静默跳过；无 root 或失败
 *  只记日志，不弹 toast、不炸进程）。只做同步，不杀/重启正在跑的守护进程——
 *  本次开机仍可能跑旧守护进程（开机脚本可能已先拉起旧二进制），下次开机
 *  才用新版。onReceive 里用 goAsync() 把活放后台线程做，别在主线程跑 su。 */
public class UpgradeReceiver extends BroadcastReceiver {

    private static final String TAG = "Ayu-go";

    @Override
    public void onReceive(Context context, Intent intent) {
        if (intent == null || intent.getAction() == null) return;
        String action = intent.getAction();
        if (!Intent.ACTION_MY_PACKAGE_REPLACED.equals(action)
                && !Intent.ACTION_BOOT_COMPLETED.equals(action)) return;
        final PendingResult result = goAsync();
        final Context appCtx = context.getApplicationContext();
        new Thread(() -> {
            try {
                MainActivity.syncBootBinary(appCtx);
            } catch (Exception e) {
                Log.w(TAG, "开机二进制同步失败：" + e.getMessage());
            } finally {
                result.finish();
            }
        }).start();
    }
}
