package com.ayugo.manager;

import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;


/** 主页数据与面板：状态卡、运行时长、异常提醒与接下来任务。只通过 host 回调读共享状态，不直接访问其它控制器内部变量。 */
final class DashboardController {
    private final MainActivity host;

    DashboardController(MainActivity host) { this.host = host; }

    /** 状态卡标题直接写状态（参考 2.0.x 的 A 布局），不再用徽章；
     *  1.0.138：主页是 KSU 式绿状态卡——在跑时标题“守护已就绪”、版本行 + PID 行
     *  显示、右下角绿环满弧 + 勾（RingView 绿模式）；没在跑时只显示一行纯文字副标题，
     *  卡片换成灰玻璃（bg_status_card_off），环和版本/PID 行隐藏。
     *  副标题 sub 只在没在跑时用（连接中 / 没起来 / 已退出）。 */
    void setKsuStatus(int state, String sub) {
        if (host.ksuStatusTitle == null) return;
        host.ksuStatusTitle.setText(state == 1 ? "守护运行中"
                : state == 0 ? "正在连接守护进程" : "守护进程未运行");
        host.ksuStatusSub.setText(sub);
        // 1.0.138：副标题只在没在跑时显示；在跑时显示版本行 + PID 行。
        if (host.ksuStatusSub != null) host.ksuStatusSub.setVisibility(state == 1 ? View.GONE : View.VISIBLE);
        if (host.homeStatusVersion != null) host.homeStatusVersion.setVisibility(state == 1 ? View.VISIBLE : View.GONE);
        if (host.homeStatusMetrics != null) host.homeStatusMetrics.setVisibility(state == 1 ? View.VISIBLE : View.GONE);
        if (host.homeStatusRing != null) host.homeStatusRing.setVisibility(state == 1 ? View.VISIBLE : View.GONE);
        // 在跑：卡片磨砂绿；没在跑：卡片灰玻璃，一眼就是“没在跑”。
        if (host.ksuStatusCard != null) {
            host.ksuStatusCard.setBackgroundResource(state == 1
                    ? R.drawable.bg_status_card_green : R.drawable.bg_status_card_off);
        }
    }

    /** 日志自动清理弹窗的状态 pill（B 样式）：已开启绿底绿字、已关闭灰底灰字，点行切换。
     *  设置页守护进程/开机自启已改回开关控件，不再用这个。 */
    void updatePill(TextView pill, boolean on) {
        if (pill == null) return;
        pill.setText(on ? "已开启" : "已关闭");
        pill.setBackgroundResource(on ? R.drawable.bg_pill_on : R.drawable.bg_pill_off);
        pill.setTextColor(host.getColor(on ? R.color.svc_tint_green : R.color.text_secondary));
    }

    /** 1.0.139：主页“运行时长”行。按守护进程进程的真实启动时间算，精确到秒。
     *  数据来源：/proc/<守护进程PID>/stat 的 starttime 字段（开机后的时钟滴答，
     *  CLK_TCK=100），启动时刻 = starttime*10 毫秒（elapsedRealtime 轴）。
     *  App 进程看不到 root 进程的 /proc（hidepid），所以用 su 读；只在 PID
     *  变化时读一次，读到后缓存（pid → 启动时刻，持久化到偏好），之后直接用
     *  缓存算，不再发 su。手动重启守护进程 → PID 变了 → 重新读 → 从 0 计。
     *  没读到时先显示“—”，读到后自动纠正；守护进程没在跑（pid<=0）时显示“—”。
     *  读失败时 30 秒内不再重试（防 su 风暴），下次报告来时再试。 */
    void updateHomeUptime(int pid) {
        if (host.homeUptimeValue == null) return;
        if (pid <= 0) {
            host.homeUptimeValue.setText("—");
            return;
        }
        if (host.daemonStartPid == pid && host.daemonStartElapsedMs >= 0) {
            long sec = (android.os.SystemClock.elapsedRealtime() - host.daemonStartElapsedMs) / 1000;
            if (sec < 0) sec = 0;
            host.homeUptimeValue.setText(Models.fmtUptime(sec).replace("已运行 ", ""));
            return;
        }
        host.homeUptimeValue.setText("—");
        if (host.daemonStartReading) return;
        if (android.os.SystemClock.elapsedRealtime() < host.daemonStartRetryAtMs) return;
        host.daemonStartReading = true;
        final int wantPid = pid;
        new Thread(() -> {
            long startMs = readDaemonStartMs(wantPid);
            UiHelper.runOnUiSafe(host, () -> {
                host.daemonStartReading = false;
                if (startMs >= 0) {
                    host.daemonStartPid = wantPid;
                    host.daemonStartElapsedMs = startMs;
                    host.prefs().edit().putInt("daemon_start_pid", wantPid)
                            .putLong("daemon_start_elapsed_ms", startMs).apply();
                } else {
                    // 读失败（无 root、进程已死、解析失败）：30 秒内不再重试。
                    host.daemonStartRetryAtMs = android.os.SystemClock.elapsedRealtime() + 30000;
                }
                // 读到了就纠正显示；读不到就保持“—”，下次报告来时再试（不瞎估）。
                if (host.report != null) updateHomeUptime(host.report.daemonPid);
            });
        }).start();
    }

    /** 读 /proc/<pid>/stat 的 starttime（开机后的时钟滴答，CLK_TCK=100），
     *  换算成 elapsedRealtime 轴的启动时刻（毫秒）。comm 不是 "Ayu-go"（PID
     *  被别的进程复用了）或读不到/解析失败时返回 -1。
     *  算式：启动时刻 = starttime * 1000 / 100 = starttime * 10（毫秒）；
     *  运行时长 = elapsedRealtime() - 启动时刻。 */
    static long readDaemonStartMs(int pid) {
        String stat = DaemonManager.runSu("cat /proc/" + pid + "/stat", 5);
        if (stat == null) return -1;
        int open = stat.indexOf('(');
        int close = stat.lastIndexOf(')');
        if (open < 0 || close <= open) return -1;
        String comm = stat.substring(open + 1, close);
        if (!comm.contains("Ayu-go")) return -1; // PID 复用：不是守护进程
        // ')' 之后是 stat 第 3 个字段起，第 22 字段 starttime 是其后第 20 个。
        String[] f = stat.substring(close + 1).trim().split("\\s+");
        if (f.length < 20) return -1;
        long ticks;
        try {
            ticks = Long.parseLong(f[19]);
        } catch (Exception e) {
            return -1;
        }
        if (ticks < 0) return -1;
        return ticks * 10; // CLK_TCK=100：1 滴答 = 10 毫秒
    }

    /** 1.0.102：取路径最后一个 / 后面的一段当文件名；没有 / 就原样返回；空返回“—”。 */
    static String fileNameOf(String path) {
        if (path == null || path.isEmpty()) return "—";
        int slash = path.lastIndexOf('/');
        if (slash < 0) return path;
        String name = path.substring(slash + 1);
        return name.isEmpty() ? path : name;
    }


    /** 主页下半：异常提醒卡（有几个异常显示几张）+ 接下来最近两个任务。
     *  rep 为 null（还没有报告）时给空状态，不留空白。 */
    void renderHomeExtras(Models.Report rep) {
        if (host.homeAlertContainer != null) {
            host.homeAlertContainer.removeAllViews();
            if (rep != null) {
                for (Models.Svc s : rep.services) {
                    if (!s.gaveUp) continue;
                    LinearLayout card = new LinearLayout(host);
                    card.setOrientation(LinearLayout.HORIZONTAL);
                    card.setGravity(Gravity.CENTER_VERTICAL);
                    card.setBackgroundResource(R.drawable.bg_alert_card);
                    card.setPadding(host.dp(16), host.dp(14), host.dp(16), host.dp(14));
                    LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
                    lp.topMargin = host.dp(12);
                    card.setLayoutParams(lp);
                    LinearLayout texts = new LinearLayout(host);
                    texts.setOrientation(LinearLayout.VERTICAL);
                    texts.setLayoutParams(new LinearLayout.LayoutParams(0,
                            LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
                    TextView title = new TextView(host);
                    title.setText(s.name + " 需要处理");
                    title.setTextSize(16);
                    title.setTypeface(null, android.graphics.Typeface.BOLD);
                    title.setTextColor(host.getColor(R.color.pill_warn_text));
                    texts.addView(title);
                    TextView sub = new TextView(host);
                    sub.setText("已放弃自动重启");
                    sub.setTextSize(14);
                    sub.setTextColor(host.getColor(R.color.pill_warn_text));
                    texts.addView(sub);
                    card.addView(texts);
                    Button restart = host.serviceAction.smallButton("重启", v -> host.serviceAction.runCmd("restart", s.id));
                    restart.setLayoutParams(new LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.WRAP_CONTENT, host.dp(40)));
                    // 缓存态（live 还没连上）：异常是旧状态，只展示不给重启，
                    // 免得拿过期状态发命令；live 报告一到就恢复。
                    if (host.reportFromCache) {
                        restart.setEnabled(false);
                        restart.setAlpha(0.45f);
                    }
                    card.addView(restart);
                    host.homeAlertContainer.addView(card);
                }
            }
        }
        if (host.homeNextContainer != null) {
            host.homeNextContainer.removeAllViews();
            if (rep == null) {
                TextView empty = host.serviceAction.simpleText("暂无数据，连接守护进程后显示");
                empty.setPadding(0, host.dp(10), 0, host.dp(10));
                host.homeNextContainer.addView(empty);
                return;
            }
            java.util.ArrayList<String[]> next = nextTaskRows(rep);
            if (next.isEmpty()) {
                TextView empty = host.serviceAction.simpleText("暂无启用任务");
                empty.setPadding(0, host.dp(10), 0, host.dp(10));
                host.homeNextContainer.addView(empty);
            }
            for (String[] r : next) {
                LinearLayout row = new LinearLayout(host);
                row.setOrientation(LinearLayout.HORIZONTAL);
                row.setGravity(Gravity.CENTER_VERTICAL);
                row.setPadding(0, host.dp(10), 0, host.dp(10));
                TextView time = new TextView(host);
                time.setText(r[0]);
                time.setTextSize(17);
                time.setTypeface(null, android.graphics.Typeface.BOLD);
                time.setTextColor(host.getColor(R.color.text_primary));
                time.setLayoutParams(new LinearLayout.LayoutParams(host.dp(72),
                        LinearLayout.LayoutParams.WRAP_CONTENT));
                row.addView(time);
                LinearLayout texts = new LinearLayout(host);
                texts.setOrientation(LinearLayout.VERTICAL);
                texts.setLayoutParams(new LinearLayout.LayoutParams(0,
                        LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
                TextView name = new TextView(host);
                name.setText(r[1]);
                name.setTextSize(16);
                name.setTextColor(host.getColor(R.color.text_primary));
                name.setSingleLine(true);
                name.setEllipsize(android.text.TextUtils.TruncateAt.END);
                texts.addView(name);
                if (!r[2].isEmpty()) {
                    TextView day = new TextView(host);
                    day.setText(r[2]);
                    day.setTextSize(13.5f);
                    day.setTextColor(host.getColor(R.color.text_secondary));
                    texts.addView(day);
                }
                row.addView(texts);
                // 点行跳定时任务页。
                row.setClickable(true);
                row.setFocusable(true);
                row.setOnClickListener(v -> host.showTab(2));
                host.homeNextContainer.addView(row);
            }
        }
    }

    /** 接下来最近两个定时任务：启用的 daily/week/month/every 统一算下一次
     *  时刻、按时刻排序取前二，时间在前、名称在后、带精确到分钟的剩余时间
     *  标签（打开/刷新时算，不轮询）；不足两个用其它启用任务（事件/开机后等无时刻表的）触发文案补。 */
    java.util.ArrayList<String[]> nextTaskRows(Models.Report rep) {
        java.util.ArrayList<Object[]> timed = new java.util.ArrayList<>();
        java.util.Calendar now = java.util.Calendar.getInstance();
        for (Models.Task task : rep.tasks) {
            if (!task.enabled || task.trigger == null) continue;
            long next = TaskTime.nextTaskMillis(task, now);
            if (next >= 0) timed.add(new Object[]{next, task});
        }
        timed.sort((a, b) -> Long.compare((Long) a[0], (Long) b[0]));
        java.util.ArrayList<String[]> rows = new java.util.ArrayList<>();
        java.util.HashSet<String> used = new java.util.HashSet<>();
        for (Object[] e : timed) {
            if (rows.size() >= 2) break;
            Models.Task task = (Models.Task) e[1];
            java.util.Calendar c = java.util.Calendar.getInstance();
            c.setTimeInMillis((Long) e[0]);
            rows.add(new String[]{String.format(java.util.Locale.US, "%02d:%02d",
                    c.get(java.util.Calendar.HOUR_OF_DAY),
                    c.get(java.util.Calendar.MINUTE)), task.name, TaskTime.remainLabel(now.getTimeInMillis(), (Long) e[0])});
            used.add(task.id);
        }
        for (Models.Task task : rep.tasks) {
            if (rows.size() >= 2) break;
            if (!task.enabled || used.contains(task.id)) continue;
            String trig = task.text == null || task.text.isEmpty() ? task.trigger : task.text;
            rows.add(new String[]{"", task.name, trig == null ? "" : trig});
        }
        return rows;
    }

}
