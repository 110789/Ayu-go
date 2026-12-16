package com.ayugo.manager;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInstaller;
import android.widget.Toast;

/** 在线更新的安装结果接收器（1.0.158）：PackageInstaller 回执。
 *  系统要用户确认安装时先发 STATUS_PENDING_USER_ACTION，带一个确认界面
 *  Intent——必须把它启动起来，否则安装会一直卡在等确认；确认后系统再发
 *  成功 / 失败。成功就删掉缓存里的 APK。exported=false，只接本 App 发的
 *  显式 PendingIntent。
 *  1.0.171：安装确认里的权限步骤被拒时，安装器也会回一个失败状态
 *  （如 INSTALL_FAILED_ABORTED: User rejected permissions），但 APK
 *  其实已经替换成功；收到失败时先对照缓存更新包与当前已安装版本，
 *  一致就按成功处理，不再误报“安装失败”。 */
public class InstallReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
        if (context == null || intent == null) return;
        int status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, -1);
        if (status == PackageInstaller.STATUS_PENDING_USER_ACTION) {
            Intent confirm = intent.getParcelableExtra(Intent.EXTRA_INTENT);
            if (confirm != null) {
                confirm.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                try {
                    context.startActivity(confirm);
                } catch (Exception e) {
                    Toast.makeText(context, "打不开安装确认界面", Toast.LENGTH_SHORT).show();
                }
            }
            return;
        }
        if (status == PackageInstaller.STATUS_SUCCESS) {
            new java.io.File(context.getCacheDir(), "Ayu-go-update.apk").delete();
            Toast.makeText(context, "更新完成", Toast.LENGTH_SHORT).show();
            return;
        }
        if (status == PackageInstaller.STATUS_FAILURE
                || status == PackageInstaller.STATUS_FAILURE_ABORTED
                || status == PackageInstaller.STATUS_FAILURE_BLOCKED
                || status == PackageInstaller.STATUS_FAILURE_CONFLICT
                || status == PackageInstaller.STATUS_FAILURE_INCOMPATIBLE
                || status == PackageInstaller.STATUS_FAILURE_INVALID
                || status == PackageInstaller.STATUS_FAILURE_STORAGE) {
            if (updateActuallyInstalled(context)) {
                new java.io.File(context.getCacheDir(), "Ayu-go-update.apk").delete();
                Toast.makeText(context, "更新完成", Toast.LENGTH_SHORT).show();
                return;
            }
            String msg = intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE);
            Toast.makeText(context, "安装失败" + (msg == null || msg.isEmpty() ? "" : "：" + msg),
                    Toast.LENGTH_LONG).show();
        }
    }

    /** 对照缓存里的更新包与当前已安装版本：版本号一致说明 APK 已替换成功，
     *  安装器回的失败只是权限步骤被拒的误报。读不到任一版本时返回 false，
     *  保持原来的失败提示。 */
    private boolean updateActuallyInstalled(Context context) {
        try {
            java.io.File apk = new java.io.File(context.getCacheDir(), "Ayu-go-update.apk");
            if (!apk.exists()) return false;
            android.content.pm.PackageInfo target =
                    context.getPackageManager().getPackageArchiveInfo(apk.getAbsolutePath(), 0);
            if (target == null || target.versionName == null) return false;
            android.content.pm.PackageInfo installed =
                    context.getPackageManager().getPackageInfo(context.getPackageName(), 0);
            // 版本名 + 版本号都一致才算装上了：只比版本名时，
            // 同名不同号的重装失败会被误报成成功。
            return installed != null
                    && target.versionName.equals(installed.versionName)
                    && target.versionCode == installed.versionCode;
        } catch (Exception e) {
            return false;
        }
    }
}
