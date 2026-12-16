package com.ayugo.manager;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.util.Log;

import java.util.ArrayList;
import java.util.List;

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
 * 守护进程发广播的命令（root，1.0.109 起带 token）：
 *   am broadcast -n com.ayugo.manager/.NotifyReceiver
 *     -a com.ayugo.manager.NOTIFY
 *     --es tag <tag> --es title <标题> --es body <内容>
 *     --es token <token>
 *
 * 通知鉴权（1.0.109 起，audit #4 J-P1-2 的长期修法）：广播必须带
 * 守护进程的 token，接收器先对 token，对不上就丢掉——别的 App
 * 再也不能伪造通知。token 是守护进程第一次发通知时在所管 Root 里
 * 生成的随机串（<Root>/运行状态/Ayu-go.notify-token，0600、root 写）；旧版守护
 * 进程（2.1.22）发广播不带 token，升级后它发的那几条会被丢掉，
 * 直到新守护进程接管——这个窗口认了。
 *
 * 1.0.110（A6-P1-3）：token 曾经跟着守护进程的二进制走（私有目录、
 * 开机 BOOT_BIN 两处固定家，外加 ps 反查正在跑的守护进程的二进制
 * 位置）；1.0.150 删了旧的 su 拷贝兜底目录，不再认那里的 token。
 * 1.0.152：token 搬进 Root/运行状态/（<Root>/运行状态/Ayu-go.notify-token），按管理
 * 目录读，不再按二进制读；候选目录是默认管理目录、偏好里的管理
 * 目录、正在跑的守护进程的目录（无 --dir 的用选择文件锚点反查）。
 * 升级窗口：旧守护进程（token 还在二进制旁）发的那几条通知会被
 * 丢掉，直到新守护进程接管并在 Root 里生成新 token——这个窗口认了，
 * 与 2.1.22 那次同款。
 * 广播的 token 对上其中任何一个已知 token 即接受（多实例各有自己
 * 的 token）。丢弃时只记一笔原因日志（没带 token / 读不到存着的
 * token / token 对不上），绝不记 token 值。
 *
 * 显式广播（-n 指到这个接收器），App 没在前台也能收到；系统会在
 * 需要时把 App 进程拉起来再投递。接收器要在 AndroidManifest 里
 * 注册并 exported=true，不然 root 的 am 发不进来。
 */
public class NotifyReceiver extends BroadcastReceiver {
    public static final String ACTION_NOTIFY = "com.ayugo.manager.NOTIFY";
    private static final String TAG = "AyuNotify";
    private static final String TOKEN_EXTRA = "token";
    private static final String TOKEN_FILE = "Ayu-go.notify-token";
    // 渠道改名（1.0.82 起）：旧的 ayu_notify 渠道在 dumpsys 里带
    // mDisableNotifChannelReasonCode=29，通知只进队不发出
    //（numEnqueuedByApp=1、numPostedByApp=0），疑似被 ColorOS  disable
    // 了。换个新渠道 ID 另起一个，旧的顺手删掉。
    private static final String CHANNEL_ID = "ayu_alert";
    private static final String OLD_CHANNEL_ID = "ayu_notify";
    // A7-P2-17：旧渠道只删一次。接收器进程每次都可能是全新的，static boolean
    // 拦不住重复删除，用 SharedPreferences 记下来。
    private static final String PREFS = "ayu_native";
    private static final String PREF_OLD_CHANNEL_DELETED = "old_channel_deleted";

    @Override
    public void onReceive(Context context, Intent intent) {
        if (intent == null || !ACTION_NOTIFY.equals(intent.getAction())) return;
        String tag = intent.getStringExtra("tag");
        String title = intent.getStringExtra("title");
        String body = intent.getStringExtra("body");
        if (tag == null || tag.isEmpty() || title == null || title.isEmpty()) return;
        if (body == null) body = "";
        // 通知鉴权（1.0.109 起）：广播没带 token 直接丢掉，只记一笔
        // 原因日志，不记 token 值。
        String token = intent.getStringExtra(TOKEN_EXTRA);
        if (token == null || token.isEmpty()) {
            Log.w(TAG, "丢弃通知：广播没带 token");
            return;
        }
        // A6-P2-1：token 对比要跑 su（最坏一次挂起的 su 堵约 10 秒，
        // 两路就是约 20 秒），绝不能堵广播主线程。goAsync 后挪到
        // 后台线程做，完事调 pendingResult.finish()。
        final BroadcastReceiver.PendingResult pending = goAsync();
        final Context appCtx = context.getApplicationContext();
        final String finalBody = body;
        new Thread(() -> {
            try {
                if (!tokenMatches(appCtx, token)) {
                    Log.w(TAG, "丢弃通知：token 对不上或读不到存着的 token");
                    return;
                }
                postNotification(appCtx, tag, title, finalBody);
            } catch (Throwable e) {
                Log.w(TAG, "发通知失败", e);
            } finally {
                pending.finish();
            }
        }).start();
    }

    private static void postNotification(Context context, String tag, String title, String body) {
        NotificationManager nm = (NotificationManager) context.getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm == null) return;

        // 通知渠道（Android 8+ 必须有渠道才能发通知）。重要性 HIGH 才会
        // 弹横幅、更容易被看见。
        // A7-P2-17：渠道只在不存在时创建，旧渠道只删一次——之前每条通知
        // 都删旧渠道 + 重建渠道，纯浪费两次系统调用。
        // minSdk 26 = Android 8，渠道 API 恒可用，不再判版本。
        {
            if (nm.getNotificationChannel(CHANNEL_ID) == null) {
                NotificationChannel ch = new NotificationChannel(CHANNEL_ID, "服务提醒", NotificationManager.IMPORTANCE_HIGH);
                ch.setDescription("服务异常、恢复与定时任务失败的提醒");
                nm.createNotificationChannel(ch);
            }
            // 旧渠道 1.0.82 起已废：删过一次就记下来，不再每条通知都删。
            // getNotificationChannel(OLD)==null 时也记下来（已被删/从未建过），
            // 免得以后每次都查一次偏好之外再调一次系统调用。
            android.content.SharedPreferences prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
            if (!prefs.getBoolean(PREF_OLD_CHANNEL_DELETED, false)) {
                try { nm.deleteNotificationChannel(OLD_CHANNEL_ID); } catch (Exception ignored) {}
                prefs.edit().putBoolean(PREF_OLD_CHANNEL_DELETED, true).apply();
            }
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

    /** 读存着的通知 token（A6-P1-3）：token 文件是 root 写的 0600，App 自己读不到，
     * 用 su cat 读（.last-dir 也是这么读的，见 DaemonManager.resolveDaemonRoot）。
     * 候选目录——默认管理目录、偏好里的管理目录、正在跑的守护进程的目录
     * （无 --dir 的用选择文件锚点反查，DaemonManager.resolveDaemonRoot）——
     * 各取 <Root>/运行状态/Ayu-go.notify-token。token 1.0.152 起在 Root/运行状态/ 里，不再放二进制旁。
     *
     * 1.0.111：不能一次 cat 全读——cat 只要有一个文件不存在就
     * 以 1 退出，runSuRaw 见非零退出就把全部输出都丢掉（返回
     * null）；真机上通常只有一个 token 文件存在，另外两处固定
     * 路径是缺的，合起来 cat 永远 exit 1，通知就全被丢掉。
     * 所以逐个文件 cat，各自 `2>/dev/null; echo;`，最后补一个
     * `true` 兜底，保证 shell 恒 exit 0，仍是一次 su 调用。
     * echo 还负责分隔：token 文件里没有结尾换行（Go 只写 32
     * 个十六进制字符），两个 token 存在时会粘成一行，32 位
     * 校验就把两个都拒了；每 cat 一个就 echo 一次，保证一
     * token 一行。返回全部已知 token；多实例各有自己的 token，
     * 广播的 token 对上其中任何一个即接受。读不到返回空列表，
     * 调用方丢掉这条广播。 */
    /** token 是否对得上任一已知 token。先查固定/偏好目录（绝大多数
     *  通知都命中这里，一次 su cat 就够）；对不上再跑 ps 反查正在跑的
     *  守护进程目录（多实例/自定义目录兜底）——原来每条通知都先跑一遍
     *  ps 全表再 cat，纯浪费。比较用 MessageDigest.isEqual 做定长
     *  时间比较，不用 String.equals 逐字短路。 */
    private static boolean tokenMatches(Context context, String token) {
        List<String> roots = new ArrayList<>();
        roots.add(DaemonManager.FIXED_ROOT);
        String saved = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).getString("root_dir", "");
        if (saved != null && !saved.isEmpty() && !roots.contains(saved)) roots.add(saved);
        if (anyTokenMatches(readTokensFromRoots(roots), token)) return true;
        List<String> extra = new ArrayList<>();
        for (DaemonManager.DaemonProc d : DaemonManager.findAllDaemonProcs()) {
            String r = (d.root != null && !d.root.isEmpty()) ? d.root : DaemonManager.resolveDaemonRoot(d);
            if (r != null && !r.isEmpty() && !roots.contains(r) && !extra.contains(r)) extra.add(r);
        }
        return !extra.isEmpty() && anyTokenMatches(readTokensFromRoots(extra), token);
    }

    private static boolean anyTokenMatches(List<String> expected, String token) {
        byte[] given = token.getBytes(java.nio.charset.StandardCharsets.UTF_8);
        boolean ok = false;
        for (String e : expected) {
            // 不短路：全部比完再返回，避免比较耗时泄露命中位置。
            ok |= java.security.MessageDigest.isEqual(
                    e.getBytes(java.nio.charset.StandardCharsets.UTF_8), given);
        }
        return ok;
    }

    private static List<String> readTokensFromRoots(List<String> roots) {
        List<String> paths = new ArrayList<>();
        for (String root : roots) paths.add(root + "/运行状态/" + TOKEN_FILE);
        StringBuilder cmd = new StringBuilder();
        for (String p : paths) {
            cmd.append("cat ").append(DaemonManager.shellQuote(p))
                    .append(" 2>/dev/null; echo; ");
        }
        cmd.append("true");
        String out = DaemonManager.runSu(cmd.toString(), 5);
        List<String> tokens = new ArrayList<>();
        if (out == null) return tokens;
        // A6-P2-2：按行扫，只取符合 32 位小写十六进制的那一行当 token
        // （与 Go 的 validNotifyToken 同一规则）——cat 输出里混进 su
        // 的一行警告/横幅（stderr 已合并进 stdout）也不怕。
        for (String line : out.split("\n")) {
            String tk = line.trim();
            if (isNotifyToken(tk) && !tokens.contains(tk)) tokens.add(tk);
        }
        return tokens;
    }

    /** 32 位小写十六进制（与 Go 的 validNotifyToken 同一规则）。 */
    private static boolean isNotifyToken(String s) {
        if (s == null || s.length() != 32) return false;
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (!((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'))) return false;
        }
        return true;
    }
}
