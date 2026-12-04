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
 *  显式 PendingIntent。 */
public class InstallReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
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
            String msg = intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE);
            Toast.makeText(context, "安装失败" + (msg == null || msg.isEmpty() ? "" : "：" + msg),
                    Toast.LENGTH_LONG).show();
        }
    }
}
