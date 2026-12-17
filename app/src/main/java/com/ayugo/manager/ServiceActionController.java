package com.ayugo.manager;

import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.util.Log;
import android.view.View;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;


/** 服务/任务操作：点图标启停防连点、命令发送去重、编辑/日志/删除入口。快速连点由 cmdsInFlight 与 300ms 延时取消兜底。 */
final class ServiceActionController {
    private final MainActivity host;

    ServiceActionController(MainActivity host) { this.host = host; }

    /** Activity 销毁：清掉未发出的延时启停，销毁后不再发命令。 */
    void destroy() {
        host.pendingIconToggles.clear();
    }

    /** J-P2-5：最新 report 里该服务是不是已经处在期望的运行态（是则延时命令已过时，不再发）。 */
    boolean isSvcStateNow(String id, boolean running) {
        if (host.report == null) return false;
        for (Models.Svc cur : host.report.services) {
            if (cur.id.equals(id)) return cur.running == running;
        }
        return false;
    }

    /** J-P2-5：最新 report 里该任务是不是已经处在期望的启用态。 */
    boolean isTaskEnabledNow(String id, boolean enabled) {
        if (host.report == null) return false;
        for (Models.Task cur : host.report.tasks) {
            if (cur.id.equals(id)) return cur.enabled == enabled;
        }
        return false;
    }

    /** 点图标启停的 300ms 延时：同一 key 已有一笔待发时，这次点击取消它
     *  （防误触的后悔路），不排新的一笔；没有待发才排，300ms 后执行 action。
     *  用 uiHandler 而不是图标自己的 postDelayed：列表重建 detach 图标时
     *  回调不会被取消（1.0.69 的教训）。 */
    void postIconToggle(String key, Runnable action) {
        Runnable pending = host.pendingIconToggles.remove(key);
        if (pending != null) {
            host.uiHandler.removeCallbacks(pending);
            return;
        }
        Runnable[] holder = new Runnable[1];
        holder[0] = () -> {
            host.pendingIconToggles.remove(key, holder[0]);
            action.run();
        };
        host.pendingIconToggles.put(key, holder[0]);
        host.uiHandler.postDelayed(holder[0], 300);
    }

    // ---------- 小部件 ----------


    TextView simpleText(String s) {
        TextView tv = new TextView(host);
        tv.setText(s);
        tv.setTextSize(14);
        tv.setTextColor(host.getColor(R.color.text_secondary));
        return tv;
    }

    /** 行里最后一个按钮去掉右边的 8dp 间距，不然整行右边会短一截。 */
    void noTrailingMargin(LinearLayout row) {
        int n = row.getChildCount();
        if (n == 0) return;
        View last = row.getChildAt(n - 1);
        LinearLayout.LayoutParams lp = (LinearLayout.LayoutParams) last.getLayoutParams();
        lp.setMargins(lp.leftMargin, lp.topMargin, 0, lp.bottomMargin);
        last.setLayoutParams(lp);
    }

    Button smallButton(String text, View.OnClickListener onClick) {
        Button b = baseChipButton(text, R.color.text_primary, 8, onClick);
        b.setEllipsize(android.text.TextUtils.TruncateAt.END);
        // 1.0.223：展开按钮统一矮一档（40dp 高、8dp 间距），服务/定时/主页异常卡共用。
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(0, host.dp(40), 1f);
        lp.setMargins(0, 0, host.dp(8), 0);
        b.setLayoutParams(lp);
        return b;
    }

    /** 卡片小按钮与弹窗 chipButton 共用的底座（样式只此一处）。 */
    Button baseChipButton(String text, int textColorRes, int padDp,
                                  View.OnClickListener onClick) {
        Button b = new Button(host);
        b.setText(text);
        b.setTextSize(12); // 1.0.223：展开按钮字小一档
        b.setSingleLine(true);
        b.setTextColor(host.getColor(textColorRes));
        b.setBackgroundResource(R.drawable.bg_chip);
        // 1.0.160：按钮按压晕开（16dp 圆角版，与 bg_chip 同弧度）。
        b.setForeground(host.getDrawable(R.drawable.fg_press_tint_chip));
        b.setStateListAnimator(null);
        b.setElevation(0f);
        b.setPadding(host.dp(padDp), 0, host.dp(padDp), 0);
        if (onClick != null) b.setOnClickListener(onClick);
        return b;
    }

    /** 主操作（立即运行/启动）：1.0.113 起与普通按钮同底同色，只加粗——
     * 用户要求按键不显示颜色，蓝底白字不再用。 */
    Button smallButtonPrimary(String text, View.OnClickListener onClick) {
        Button b = smallButton(text, onClick);
        b.setTypeface(null, android.graphics.Typeface.BOLD);
        return b;
    }


    void openEditService(Models.Svc s) {
        Intent i = new Intent(host, AddServiceActivity.class);
        i.putExtra("edit", true);
        i.putExtra("running", s.running);
        i.putExtra("id", s.id);
        i.putExtra("name", s.name);
        i.putExtra("kind", s.kind);
        i.putExtra("exe", s.exe);
        i.putExtra("args", s.args);
        i.putExtra("start_cmd", s.startCmd);
        i.putExtra("stop_cmd", s.stopCmd);
        i.putExtra("port", s.port);
        i.putExtra("url", s.url);
        i.putExtra("match", s.match);
        i.putExtra("dir", s.dir);
        i.putExtra("auto", s.auto);
        i.putExtra("restart", s.restart);
        i.putExtra("log", s.log);
        i.putExtra("log_dir", s.logDir); // 1.0.118：编辑时把日志目录带过去回填
        i.putExtra("icon", s.icon); // 1.0.74：编辑时把当前图标带过去回填选择器
        // 1.0.182：新功能字段回填
        i.putExtra("app_package", s.appPackage);
        i.putExtra("app_background", s.appBackground);
        i.putExtra("app_bg_mode", s.appBgMode);
        i.putExtra("app_service_class", s.appServiceClass);
        i.putExtra("health_kind", s.healthKind);
        i.putExtra("health_target", s.healthTarget);
        i.putExtra("health_interval_sec", s.healthIntervalSec);
        i.putExtra("health_fail_limit", s.healthFailLimit);
        i.putExtra("start_after_unlock", s.startAfterUnlock);
        i.putExtra("depends_on", s.dependsOn);
        i.putExtra("cond_charging", s.condCharging);
        i.putExtra("cond_wifi_ssid", s.condWifiSsid);
        i.putExtra("cond_time_start", s.condTimeStart);
        i.putExtra("cond_time_end", s.condTimeEnd);
        host.startActivity(i);
    }

    void openEditTask(Models.Task t) {
        Intent i = new Intent(host, AddTaskActivity.class);
        i.putExtra("edit", true);
        i.putExtra("id", t.id);
        i.putExtra("name", t.name);
        i.putExtra("trigger", t.trigger);
        i.putExtra("cmd", t.cmd);
        i.putExtra("dir", t.dir);
        i.putExtra("timeout", t.timeoutSec);
        i.putExtra("enabled", t.enabled);
        i.putExtra("icon", t.icon); // 1.0.130：编辑时把当前任务图标带过去回填选择器
        i.putExtra("cond_charging", t.condCharging);
        i.putExtra("cond_wifi_ssid", t.condWifiSsid);
        i.putExtra("cond_unlock", t.condUnlock);
        i.putExtra("cond_miss", t.condMiss);
        i.putExtra("notify_fail_off", t.notifyFailOff);
        i.putExtra("wake_off", t.wakeOff);
        host.startActivity(i);
    }

    void openTune(Models.Svc s) {
        Intent it = new Intent(host, TuneActivity.class);
        it.putExtra("id", s.id);
        it.putExtra("name", s.name);
        it.putExtra("restart", s.restart);
        it.putExtra("max_restarts", s.maxRestarts);
        it.putExtra("backoff_max_sec", s.backoffMaxSec);
        it.putExtra("stable_sec", s.stableSec);
        it.putExtra("stop_timeout_sec", s.stopTimeoutSec);
        it.putExtra("stop_signal", s.stopSignal);
        it.putExtra("start_delay_sec", s.startDelaySec);
        org.json.JSONArray envArr = new org.json.JSONArray();
        for (String e : s.env) envArr.put(e);
        it.putExtra("env_json", envArr.toString());
        host.startActivity(it);
    }

    void openLog(String title, String path) {
        Intent it = new Intent(host, LogActivity.class);
        it.putExtra("title", title);
        it.putExtra("path", path);
        host.startActivity(it);
    }

    /** 服务面板（1.0.84 起）：全屏打开这个服务自带的网页面板。
     *  地址由 url/port 归一化出来；没填时卡片上根本不显示按钮，
     *  这里空串直接返回是防御。 */
    void openPanel(Models.Svc s) {
        String url = PanelActivity.resolvePanelUrl(s.url, s.port);
        if (url.isEmpty()) return;
        Intent it = new Intent(host, PanelActivity.class);
        it.putExtra("panel_url", url);
        host.startActivity(it);
    }

    // ---------- 操作 ----------

    /** 通知被关时在设置页提示一行（J-P2-9）：权限被拒或 ayu_alert 渠道被用户禁掉，
     *  通知都会静默丢失；渠道还没建出来（一次通知都没发过）时不提示。 */
    void refreshNotifyHint() {
        if (host.tvNotifyHint == null) return;
        boolean disabled = false;
        try {
            android.app.NotificationManager nm = (android.app.NotificationManager)
                    host.getSystemService(Context.NOTIFICATION_SERVICE);
            if (nm != null) {
                if (!nm.areNotificationsEnabled()) {
                    disabled = true;
                } else {
                    android.app.NotificationChannel ch = nm.getNotificationChannel("ayu_alert");
                    if (ch != null && ch.getImportance() == android.app.NotificationManager.IMPORTANCE_NONE) {
                        disabled = true;
                    }
                }
            }
        } catch (Exception e) {
            Log.w(host.TAG, "查通知状态失败", e);
        }
        host.tvNotifyHint.setVisibility(disabled ? View.VISIBLE : View.GONE);
        if (disabled) host.tvNotifyHint.setText("通知已关闭，服务异常与任务失败的提醒收不到，请在系统设置里打开本 App 的通知。");
    }

    /** Android 13+ 的通知权限：守护进程用 root 发系统通知也要这个包开着通知。
     *  只在没开时弹一次系统授权；拒绝了也不再追问（不再弹）。 */
    void requestNotificationPermission() {
        // J-P2-1：弹过一次就记下来，拒绝后下次进 App 不再重弹（之前注释写“只弹一次”但没有持久化标记）。
        if (android.os.Build.VERSION.SDK_INT < 33) return;
        if (host.checkSelfPermission(android.Manifest.permission.POST_NOTIFICATIONS)
                == android.content.pm.PackageManager.PERMISSION_GRANTED) return;
        if (host.prefs().getBoolean("notification_prompt_shown", false)) return;
        host.prefs().edit().putBoolean("notification_prompt_shown", true).apply();
        host.requestPermissions(new String[]{android.Manifest.permission.POST_NOTIFICATIONS}, 1004);
    }

    void runCmd(String cmd, String... args) {
        runCmd(cmd, null, args);
    }

    /** after：命令完成（无论成败）后在主线程跑一次，如恢复被禁用的图标。 */
    void runCmd(String cmd, Runnable after, String... args) {
        DaemonClient c = host.client;
        if (c == null) {
            host.toast("守护进程还没连上");
            if (after != null) after.run();
            return;
        }
        // 同一命令还在执行时连点不重复发（重启/运行/删除连点两下
        // 原来会发两次）；after 照常回调，图标不卡在禁用态。
        final String flightKey = cmd + "\u0000" + java.util.Arrays.toString(args);
        if (!host.cmdsInFlight.add(flightKey)) {
            if (after != null) after.run();
            return;
        }
        // restart/stop/svc.del 都可能等服务停满 stopTimeoutSec，超时统一按
        // max(60, stopTimeoutSec + 15) 算（主线程先算好，后台线程不再读
        // report，免得和列表重排并发改 list 撞上）。
        final boolean svcCmd = "restart".equals(cmd) || "stop".equals(cmd)
                || "svc.del".equals(cmd);
        final int timeoutSec = svcCmd
                ? svcCmdTimeoutSec(args.length > 0 ? args[0] : "") : 0;
        new Thread(() -> {
            try {
                String msg = svcCmd
                        ? c.cmdTimeout(cmd, timeoutSec, args)
                        : c.cmd(cmd, args);
                UiHelper.runOnUiSafe(host, () -> {
                    if (!msg.isEmpty()) host.toast(msg);
                    host.serviceStatus.refreshReport(false);
                    if (after != null) after.run();
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> {
                    host.toast("失败：" + e.getMessage());
                    host.serviceStatus.refreshReport(false);
                    if (after != null) after.run();
                });
            } finally {
                host.cmdsInFlight.remove(flightKey);
            }
        }).start();
    }

    /** restart/stop/svc.del 超时按服务的 stopTimeoutSec 算：
     *  max(60, stopTimeoutSec + 15)。守护进程侧最坏耗时约 stopTimeout +
     *  2 秒 + waitReady 10 秒，写死 60 秒时 stopTimeout 拉大的服务会先
     *  超时报假失败、守护进程侧随后却执行成功。报告里找不到该服务时
     *  用默认 60 秒。 */
    int svcCmdTimeoutSec(String svcId) {
        if (host.report != null) {
            for (Models.Svc s : host.report.services) {
                if (s.id.equals(svcId)) return Math.max(60, s.stopTimeoutSec + 15);
            }
        }
        return DaemonClient.RESTART_TIMEOUT_SEC;
    }

    void confirmDeleteService(Models.Svc s) {
        // 1.0.132：client 还没连上（缓存刚画出来、live 还没到）时不弹确认框，
        // 直接提示；runCmd 里本来也有同样的 guard，这里提前拦是让用户不用多点一次确认。
        if (host.client == null) {
            host.toast("守护进程还没连上");
            return;
        }
        confirmDelete("确定删除服务「" + s.name + "」的登记吗？只删登记，不动文件。",
                () -> runCmd("svc.del", s.id));
    }

    void confirmDeleteTask(Models.Task t) {
        // 1.0.132：同上，client 没连上时不弹确认框，直接提示。
        if (host.client == null) {
            host.toast("守护进程还没连上");
            return;
        }
        confirmDelete("确定删除任务「" + t.name + "」吗？",
                () -> runCmd("task.del", t.id));
    }

    /** D-J19：两处删除确认除文案与命令外完全相同，抽成一个。 */
    void confirmDelete(String message, Runnable onDelete) {
        AlertDialog d = new AlertDialog.Builder(host)
                .setMessage(message)
                .setPositiveButton("删除", (dlg, w) -> onDelete.run())
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
    }
}
