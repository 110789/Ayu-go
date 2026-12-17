package com.ayugo.manager;

import android.util.Log;

import org.json.JSONObject;

/** 服务状态刷新：报告缓存、刷新去重、报告应用与主页/列表分发。重复刷新由 refreshRunning+pendingRefresh 合并。 */
final class ServiceStatusController {
    private final MainActivity host;

    volatile boolean refreshRunning = false;
    volatile boolean pendingRefresh = false;
    int refreshFailCount = 0;
    String lastSavedReportJson = null;
    boolean alarmDead = false;

    ServiceStatusController(MainActivity host) { this.host = host; }

    // ---------- 即时启动：上次报告的缓存读写（1.0.132） ----------

    /** 存一份 live 报告的原始 JSON 到 last_report.json。只在 bootstrap/refresh
     *  的工作线程里调，文件很小（几 KB）；写失败就静默丢掉——下次启动当没有缓存，
     *  live 路径不受影响。 */
    synchronized void saveLastReport(String json) {
        if (json == null || json.isEmpty() || json.equals(lastSavedReportJson)) return;
        try {
            java.io.File f = new java.io.File(host.getFilesDir(), host.LAST_REPORT_FILE);
            java.io.File tmp = new java.io.File(host.getFilesDir(), host.LAST_REPORT_FILE + ".tmp");
            try (java.io.FileOutputStream fos = new java.io.FileOutputStream(tmp)) {
                fos.write(json.getBytes("UTF-8"));
            }
            // 先写临时文件再改名：写一半进程被杀不会留下半截缓存。
            if (tmp.renameTo(f)) lastSavedReportJson = json;
        } catch (Exception ignored) {
            // 缓存写失败不影响 live 路径。
        }
    }

    /** 冷启动时读缓存并纯 UI 渲染（不碰 client、不发 IPC）。成功返回 true，
     *  文件不存在/损坏/解析失败返回 false，调用方照旧走不静默的 bootstrap。 */
    boolean renderLastReport() {
        try {
            java.io.File f = new java.io.File(host.getFilesDir(), host.LAST_REPORT_FILE);
            if (!f.exists() || f.length() > (4 << 20)) return false;
            String json;
            try (java.io.FileInputStream fis = new java.io.FileInputStream(f)) {
                byte[] buf = new byte[(int) f.length()];
                int read = 0;
                while (read < buf.length) {
                    int n = fis.read(buf, read, buf.length - read);
                    if (n < 0) break;
                    read += n;
                }
                json = new String(buf, 0, read, "UTF-8");
            }
            Models.Report rep = Models.Report.from(new JSONObject(json));
            applyCachedReport(rep);
            return true;
        } catch (Exception ignored) {
            // 缓存损坏/解析失败：静默忽略，走原来的连接中界面。
            return false;
        }
    }

    void refreshReport(boolean toastOnFail) {
        DaemonClient c = host.client;
        if (c == null) return;
        if (refreshRunning) {
            // 上一轮还没回来，跳过这一轮，不让旧报告覆盖新界面；但记一笔，等本轮回来再补刷一次（B9）。
            pendingRefresh = true;
            return;
        }
        refreshRunning = true;
        new Thread(() -> {
            try {
                JSONObject repJson = c.report();
                Models.Report rep = Models.Report.from(repJson);
                // 1.0.132：live 报告到手就存一份（工作线程里写，几 KB，不拖 live 路径），
                // 下次冷启动先画它。
                saveLastReport(repJson.toString());
                refreshFailCount = 0;
                UiHelper.runOnUiSafe(host, () -> applyReport(rep));
            } catch (Exception e) {
                refreshFailCount++;
                if (toastOnFail) UiHelper.runOnUiSafe(host, () -> host.toast("刷新失败：" + e.getMessage()));
                // J-P1-10：连续两次刷不到，守护进程大概率已死，别再拿着 stale client
                // 显示旧的“运行中”；client 置空并弹出带重试的状态条（点重试走 bootstrap 重连）。
                if (refreshFailCount >= 2) {
                    refreshFailCount = 0;
                    UiHelper.runOnUiSafe(host, () -> {
                        host.client = null;
                        // 1.0.117：守护进程连不上时设置页徽标也纠成“已退出”。
                        host.setSettingsDaemon(false, host.rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : host.rootDir, host.lastConfigPath);
                        host.event.showStatus("守护进程连不上了，点重试可以重新连接。", true);
                    });
                }
            } finally {
                refreshRunning = false;
                // 1.0.221：补刷统一在收尾消费（成功失败都消费），不再靠 applyReport：
                // 原来主线程先跑 applyReport 时 refreshRunning 还没清，补刷会被
                // 重新置 pending 后无人消费而丢失。
                if (pendingRefresh) {
                    pendingRefresh = false;
                    UiHelper.runOnUiSafe(host, () -> refreshReport(false));
                }
            }
        }).start();
    }

    /** live 报告（bootstrap / refresh 成功）入口：渲染 + 客户端相关的收尾。
     *  客户端收尾只走这里——daemon 不想要时发 quit、上一轮被挡掉的刷新补刷一次；
     *  缓存渲染走 applyCachedReport，绝不碰 client。 */
    void applyReport(Models.Report rep) {
        refreshFailCount = 0; // bootstrap 成功也清失败计数，别和 refresh 的失败凑成误判
        host.reportFromCache = false; // live 报告：主页异常卡的重启按钮恢复可用
        // 用户在连接过程中就把开关拨到关了：刚连上的守护进程直接退出，开关保持关。
        // 刷新（refreshReport）也会走到这里，逻辑一样：不要无条件把开关推回开。
        // 先把 client 摘下来再渲染，quit 线程随后按它发命令（见 quitDaemonClient）。
        DaemonClient quitTarget = null;
        if (!host.daemonWanted && host.client != null) {
            quitTarget = host.client;
            host.client = null;
        }
        renderReport(rep);
        if (quitTarget != null) quitDaemonClient(quitTarget);
        // 补刷由 refreshReport 的 finally 统一消费，这里不再处理。
    }

    /** 纯 UI 渲染：pill 数字、状态卡、设置页守护进程行、服务/任务列表。
     *  不碰 client、不发任何 IPC——live 渲染（applyReport）与缓存渲染
     *  （applyCachedReport）共用这一份代码。 */
    void renderReport(Models.Report rep) {
        host.report = rep;
        int running = 0;
        for (Models.Svc s : rep.services) if (s.running) running++;
        int stopped = rep.services.size() - running;
        // 1.0.138：主页信息卡——服务行、定时任务行（已启用数，1.0.135 的产品定义：
        // 数 t.enabled，文案仍是“定时任务 X 个在运行”，绝不改回只数正在执行的）、
        // 运行时长行、内存行。1.0.143：服务行副文只写运行数，未运行数改走右侧橙色药丸
        // （M>0 才显示）。renderReport 也是缓存渲染（1.0.132）的入口，改一处两边一致。
        if (host.homeSvcValue != null) {
            host.setTextIfChanged(host.homeSvcValue, String.valueOf(running));
        }
        if (host.homeSvcTotal != null) {
            host.setTextIfChanged(host.homeSvcTotal, "共 " + rep.services.size() + " 个");
        }
        int enabledTasks = 0;
        for (Models.Task t : rep.tasks) if (t.enabled) enabledTasks++;
        if (host.homeTaskValue != null) {
            host.setTextIfChanged(host.homeTaskValue, String.valueOf(enabledTasks));
        }
        if (host.homeTaskTotal != null) {
            host.setTextIfChanged(host.homeTaskTotal, "共 " + rep.tasks.size() + " 个");
        }
        // 1.0.139：运行时长按守护进程进程的真实启动时间算（见 updateHomeUptime），
        // 不再用开机时长减 60 秒估；手动重启后 PID 变了会重读，从 0 重新计。
        host.dashboard.updateHomeUptime(rep.daemonPid);
        if (host.homeMemValue != null) {
            host.setTextIfChanged(host.homeMemValue, Models.fmtMem(rep.daemonMemKb));
        }
        // 1.0.138：服务页筛选 pill 带实时数量（默认运行中；严格二态，1.0.114 起）。
        host.setTextIfChanged(host.filterRunning, "运行中 " + running);
        host.setTextIfChanged(host.filterStopped, "未运行 " + stopped);
        // 监督间隔行回填（用户正在弹窗里输入时不回填，不然刚输的数字会被定时刷新重置——
        // 弹窗是局部 EditText，这里只改行上的摘要文字，弹窗里的输入框不受影响）。
        host.setSettingsInterval(rep.checkSec);
        host.lastConfigPath = rep.configPath;
        if (!host.daemonWanted) {
            // 用户在连接过程中就把开关拨到关了：界面显示“已退出”，开关保持关；
            // 发 quit 的收尾在 applyReport 里（quitDaemonClient），这里只做纯 UI。
            host.setDaemonSwitch(false);
            host.dashboard.setKsuStatus(2, "守护进程已退出");
            host.setSettingsDaemon(false, rep.root, host.lastConfigPath);
            host.event.showStatus("守护进程已退出，打开设置页的守护进程开关可以重新拉起。", false);
        } else {
            // J9-P2-9：守护进程的 alarm_dead 健康信号——告警循环死了要看得见：
            // 每次报告都记一条日志，设置页守护进程摘要上也标出来（见 setSettingsDaemon）。
            alarmDead = rep.alarmDead;
            if (alarmDead) Log.w(host.TAG, "alarm_dead=true：守护进程告警循环已死，定时唤醒可能不触发");
            host.dashboard.setKsuStatus(1, "");
            // 状态卡版本行 + PID 行（只在守护进程在跑时显示；读不到 PID 时只隐藏 PID 行）。
            if (host.homeStatusVersion != null) {
                // 版本显示守护进程自报的 daemon_version（真正在跑的那份），
                // 老守护进程没报时退回 App 内嵌的 VERSION。
                String daemonVer = rep.daemonVersion == null || rep.daemonVersion.isEmpty()
                        ? DaemonManager.VERSION : rep.daemonVersion;
                host.setTextIfChanged(host.homeStatusVersion, "版本 " + daemonVer
                        + (rep.daemonPid > 0 ? " · PID " + rep.daemonPid : ""));
            }
            host.setDaemonSwitch(true);
            host.setSettingsDaemon(true, rep.root, rep.configPath);
        }
        host.dashboard.renderHomeExtras(rep);
        // 只重建当前页的列表，另一页记脏、切过去再建。
        if (host.currentTab == 1) host.serviceList.renderServices(); else host.serviceList.servicesDirty = true;
        if (host.currentTab == 2) host.serviceList.renderTasks(); else host.serviceList.tasksDirty = true;
    }

    /** applyReport 里 !daemonWanted 分支的 quit 收尾（原样抽出）：对刚连上的
     *  守护进程发 quit；quit 失败时 ping 核实一次，还活着就把开关推回开并提示重试。 */
    void quitDaemonClient(DaemonClient c) {
        new Thread(() -> {
            // 执行前复核：用户拨关后又立刻拨回开、bootstrap 已重连时，
            // 这条旧 quit 不能杀掉刚拉起的守护进程。
            if (host.daemonWanted || host.client != null) return;
            // A8-P2-8：quit 失败不能当成已退出——ping 核实一次。
            // 还活着：开关推回开（守护进程实际还在跑）、提示重试；
            // 下次回前台时 onResume 会静默重连（A8-P2-7）。
            // 结构限制：renderReport 已同步把界面清成“已退出”，这条失败路
            // 径只能靠 toast 纠正，不能把“已退出”再无声改回去。
            boolean dead = false;
            // J9-P2-1：发 quit 紧贴着再查一次——线程启动后用户可能
            // 已拨回开、新 bootstrap 已复用同一个守护进程连上。
            if (host.daemonWanted || host.client != null) return;
            try { c.cmd("quit"); dead = true; } catch (Exception ignored) {}
            if (!dead) {
                boolean alive = false;
                try { c.ping(); alive = true; } catch (Exception ignored2) {}
                dead = !alive;
            }
            if (!dead) {
                UiHelper.runOnUiSafe(host, () -> {
                    host.daemonWanted = true;
                    host.setDaemonSwitch(true);
                    host.toast("退出失败，请重试");
                });
            }
        }).start();
    }

    /** 1.0.132：缓存渲染——只走纯 UI 的 renderReport，绝不碰 client、绝不发 IPC；
     *  live 报告一到，bootstrap/refresh 的 applyReport 会把它替换掉。 */
    void applyCachedReport(Models.Report rep) {
        host.reportFromCache = true; // 缓存报告：异常卡只展示，重启按钮禁用
        renderReport(rep);
    }

    // ---------- 服务卡片 ----------


    /** 任务分类小标题：灰色小字。 */
}
