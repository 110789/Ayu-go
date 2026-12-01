package com.ayugo.manager;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.os.Build;

/**
 * 通知接收器（1.0.80 起）：守护进程发通知不再走 `cmd notification post`。
 *
 * 那条路在这台 ColorOS 上行不通：1.0.77/1.0.78 用 `--package` 时命令
 * 直接打印 usage（这台机的 cmd 没有 --package 这一项）；去掉 --package
 * 后命令回了 `posting for user 0`，但通知栏里什么也没出来——通知
 * 进了 shell_cmd 渠道，ColorOS 上根本不显示。用户真机两次确认。
 *
 * 所以改成守护进程发一条显式广播，App 的这个接收器收到后用自己的
 * NotificationManager 发——这才是正经的 Ayu-go 通知：带 App 的名字
 * 和机器人图标（系统按发通知的 App 显示），点一下能打开 App。
 *
 * 守护进程发广播的命令（root）：
 *   am broadcast -n com.ayugo.manager/.NotifyReceiver
 *     -a com.ayugo.manager.NOTIFY
 *     --es tag <tag> --es title <标题> --es body <内容>
 *
 * 显式广播（-n 指到这个接收器），App 没在前台也能收到；系统会在
 * 需要时把 App 进程拉起来再投递。接收器要在 AndroidManifest 里
 * 注册并 exported=true，不然 root 的 am 发不进来。
 */
public class NotifyReceiver extends BroadcastReceiver {
    public static final String ACTION_NOTIFY = "com.ayugo.manager.NOTIFY";
    // 渠道改名（1.0.82 起）：旧的 ayu_notify 渠道在 dumpsys 里带
    // mDisableNotifChannelReasonCode=29，通知只进队不发出
    //（numEnqueuedByApp=1、numPostedByApp=0），疑似被 ColorOS  disable
    // 了。换个新渠道 ID 另起一个，旧的顺手删掉。
    private static final String CHANNEL_ID = "ayu_alert";
    private static final String OLD_CHANNEL_ID = "ayu_notify";

    @Override
    public void onReceive(Context context, Intent intent) {
        if (intent == null || !ACTION_NOTIFY.equals(intent.getAction())) return;
        String tag = intent.getStringExtra("tag");
        String title = intent.getStringExtra("title");
        String body = intent.getStringExtra("body");
        if (tag == null || tag.isEmpty() || title == null || title.isEmpty()) return;
        if (body == null) body = "";

        NotificationManager nm = (NotificationManager) context.getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm == null) return;

        // 通知渠道（Android 8+ 必须有渠道才能发通知）。删掉被 disable 的
        // 旧渠道，建个新的，重要性 HIGH 才会弹横幅、更容易被看见。
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            try { nm.deleteNotificationChannel(OLD_CHANNEL_ID); } catch (Exception ignored) {}
            NotificationChannel ch = new NotificationChannel(CHANNEL_ID, "服务提醒", NotificationManager.IMPORTANCE_HIGH);
            ch.setDescription("服务异常、恢复与定时任务失败的提醒");
            nm.createNotificationChannel(ch);
        }

        // 点通知打开主界面。
        Intent open = new Intent(context, MainActivity.class);
        open.setFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_CLEAR_TOP);
        PendingIntent pi = PendingIntent.getActivity(context, 0, open,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);

        // D-J12：minSdk 26，SDK_INT >= O 恒真，pre-O 的 else 分支已删；
        // D5-4：首行与 if 内的构造重复（首行总被覆盖），且只删首行会让 b 在
        // 定值分析里“可能未初始化”编不过——if 守卫恒真，直接构造一次。
        Notification.Builder b = new Notification.Builder(context, CHANNEL_ID);
        // 小图标用 PNG 机器人（1.0.82 起）：之前用的矢量铃铛 ic_svc_bell
        // 在 ColorOS 的 SystemUI 里可能加载不出来，导致通知发不出去；
        // PNG 位图最稳妥。App 图标（机器人）本来也会显示在通知头上。
        b.setSmallIcon(R.drawable.notify_icon)
                .setContentTitle(title)
                .setContentText(body)
                .setContentIntent(pi)
                .setAutoCancel(true);
        // 同一个 tag 用同一个 id 发，新的会原地替换旧的，不会刷出多条。
        nm.notify(tag, 0, b.build());
    }
}
