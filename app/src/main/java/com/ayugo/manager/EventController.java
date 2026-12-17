package com.ayugo.manager;

import android.view.View;

import org.json.JSONObject;

/** 事件与连接生命周期：状态条、滚动/FAB、bootstrap 连接与重试。销毁时由 MainActivity 调用 destroy 取消延时回调。 */
final class EventController {
    private final MainActivity host;

    EventController(MainActivity host) { this.host = host; }

    /** Activity 销毁：取消状态条延时与 FAB 动画，销毁后不再回调。 */
    void destroy() {
        if (host.statusBar != null) host.statusBar.removeCallbacks(host.hideStatusRunnable);
        if (host.fabAdd != null) host.fabAdd.animate().cancel();
    }

    void showStatus(String text, boolean showRetry) {
        // J-P2-11：状态条与右下角 + 钮同一高度会重叠，状态条在时先把 + 钮藏起来。
        // 1.0.101：显隐统一走 updateFabVisibility()（状态条可见时它会把 FAB 藏起来）。
        host.statusBar.setVisibility(View.VISIBLE);
        updateFabVisibility();
        host.statusText.setText(text);
        host.btnStatusAction.setVisibility(showRetry ? View.VISIBLE : View.GONE);
        // 1.0.54：提示改居中悬浮 + 自己关——没重试按钮的纯通知飘 3 秒就关，不一直占着底部；
        // 带重试的（要 root / 守护进程起不来 / 目录切失败）一直留着，等用户点重试或状态恢复。
        host.statusBar.removeCallbacks(host.hideStatusRunnable);
        if (!showRetry) host.statusBar.postDelayed(host.hideStatusRunnable, 3000);
    }

    void hideStatus() {
        host.statusBar.removeCallbacks(host.hideStatusRunnable);
        host.statusBar.setVisibility(View.GONE);
        // 1.0.113：关条后 FAB 按当前滚动方向状态放回（设置页不放回），走 updateFabVisibility()。
        updateFabVisibility();
    }

    /** 1.0.113：整页 ScrollView 的滚动回调（方向式）：下滚超过 4px 藏 FAB，
     *  上滚超过 4px 或回到顶部就显示；4px 以内算抖动，不动。
     *  设置页滚动也走这里，updateFabVisibility() 会把它藏掉。 */
    void onMainScroll(int scrollY, int oldScrollY) {
        // 1.0.131：拖拽中程序触发的 auto-scroll 不动 FAB（方向状态也不改）。
        if (host.serviceDrag.svcDragging) return;
        if (host.currentTab == 0 || host.currentTab == 3) {
            // 1.0.138：主页和设置页本来就不显示 FAB，滚动回调里直接跳过。
            updateFabVisibility();
            return;
        }
        int dy = scrollY - oldScrollY;
        if (dy > 4) {
            host.fabScrollHidden = true;
        } else if (dy < -4 || scrollY == 0) {
            host.fabScrollHidden = false;
        } else {
            return; // 死区内抖动，不动
        }
        updateFabVisibility();
    }

    /** 1.0.113：FAB 最终显隐 = 页签不是设置 × 状态条不在 × 没在下滑隐藏状态。
     *  显示用 200ms 滑入动画（translationY + alpha），每次先 cancel 上一次动画，
     *  快速滚动时动画不打架。
     *  1.0.103：隐藏直接消失，不跑动画（用户要求）；先 cancel 正在跑的动画，
     *  立即置 GONE 并把位移/透明度复位，withEndAction 那套收尾逻辑随之删掉。 */
    void updateFabVisibility() {
        if (host.fabAdd == null) return;
        // 1.0.138：FAB 只在服务页（1）和任务页（2）显示，主页（0）和设置页（3）隐藏。
        boolean want = (host.currentTab == 1 || host.currentTab == 2)
                && (host.statusBar == null || host.statusBar.getVisibility() != View.VISIBLE)
                && !host.fabScrollHidden;
        if (want == host.fabShown) return;
        host.fabShown = want;
        host.fabAdd.animate().cancel();
        if (want) {
            host.fabAdd.setVisibility(View.VISIBLE);
            host.fabAdd.setTranslationY(host.dp(80));
            host.fabAdd.setAlpha(0f);
            host.fabAdd.animate().translationY(0f).alpha(1f).setDuration(200).start();
        } else {
            host.fabAdd.setVisibility(View.GONE);
            host.fabAdd.setTranslationY(0f);
            host.fabAdd.setAlpha(1f);
        }
    }

    /** 启动流程：快路径一次 su 拿状态（见 DaemonManager.ensureDaemon）；起不来时再查 root。 */
    void bootstrap() {
        bootstrap(null, false);
    }

    /** explicitRoot 非空时直接用它拉守护进程（切换配置目录时用）；平时传 null 走存下的目录。 */
    void bootstrap(String explicitRoot) {
        bootstrap(explicitRoot, false);
    }

    /** quiet=true 时不弹“正在连接守护进程…”：拨守护进程开关时开关本身和设置页状态已够说明，
     *  不再多弹一条浮动提示。失败的提示（带重试按钮）不受影响，照常弹。 */
    void bootstrap(String explicitRoot, boolean quiet) {
        // J9-P2-11：取走 onResume 置的静默重试标记（只有 onResume 来的才算，
        // 拨开关的 bootstrap(null, true) 是显式操作，不参与退避/去重）。
        boolean silentRetry = host.nextSilentRetry;
        host.nextSilentRetry = false;
        // A7-P2-13：in-flight 的 bootstrap 正在跑时不再静默丢掉新请求，
        // 而是把它排队（后来者覆盖先排队的），in-flight 结束后在 finally 里再跑一次。
        if (host.bootstrapping) {
            // A8-P2-10：空目录请求不能覆盖已排队的显式目录请求，否则新守护
            // 进程会用旧目录启动、与开机脚本指向的新目录分叉（静默分叉）。
            if (explicitRoot == null && host.pendingBootstrapRoot != null) return;
            host.pendingBootstrap = true;
            host.pendingBootstrapRoot = explicitRoot;
            host.pendingBootstrapQuiet = quiet;
            host.pendingBootstrapSilentRetry = silentRetry;
            return;
        }
        host.bootstrapping = true;
        host.btnStatusAction.setEnabled(false);
        if (!quiet) showStatus("正在连接守护进程…", false);
        new Thread(() -> {
            // 单元素数组：catch 里置位、finally 的嵌套 lambda 里读——普通局部变量
            // 两处赋值后就不是 effectively final，进不了嵌套 lambda。
            final boolean[] attemptFailed = new boolean[1];
            try {
                DaemonClient c = DaemonManager.ensureDaemon(host, explicitRoot);
                JSONObject rep = DaemonManager.lastReport != null
                        ? DaemonManager.lastReport : c.report();
                Models.Report parsed = Models.Report.from(rep);
                // 1.0.132：live 报告到手就存一份（工作线程里写，几 KB，不拖 live 路径），
                // 下次冷启动先画它。
                host.serviceStatus.saveLastReport(rep.toString());
                String migratedFrom = DaemonManager.lastMigrationFrom;
                String migrateNote = DaemonManager.lastMigrationNote;
                UiHelper.runOnUiSafe(host, () -> {
                    host.client = c;
                    host.rootDir = parsed.root;
                    host.prefs().edit().putString("root_dir", host.rootDir)
                            .putString("effective_root", parsed.root).apply();
                    host.serviceStatus.applyReport(parsed);
                    // 用户在连接过程中拨了关：applyReport 里已经显示了“已退出”状态条，别盖掉它。
                    if (host.daemonWanted) hideStatus();
                    // 启动时就预查一次开机自启状态，进设置页时开关已经是新的，不用等 su 回来。
                    host.settings.refreshAutostartState();
                    if (migratedFrom != null) {
                        host.toast("已把服务和任务搬到 App 自带目录，"
                                + parsed.services.size() + " 个服务、"
                                + parsed.tasks.size() + " 个任务，旧目录原文件保留");
                    } else if (!migrateNote.isEmpty()) {
                        host.toast(migrateNote);
                    }
                });
            } catch (Exception e) {
                attemptFailed[0] = true;
                // J9-P2-11：静默重试失败了就记下时间，下次 onResume 在 5 分钟
                // 退避期内不再重连；显式 bootstrap 的失败不记（用户点了重试就照跑）。
                if (silentRetry) host.lastSilentRetryFailedAt = System.currentTimeMillis();
                String msg = e.getMessage();
                // 起不来时再查一次 root：没 root 才按没 root 的口径提示，
                // 平时启动不为这个单独调一次 su。
                boolean noRoot = false;
                try { noRoot = !DaemonManager.hasRoot(); } catch (Exception ignored) {}
                if (noRoot) {
                    // root 提示只在第一次进软件时显示一次，之后不再重复提示。
                    boolean shown = host.prefs().getBoolean("root_prompt_shown", false);
                    if (!shown) host.prefs().edit().putBoolean("root_prompt_shown", true).apply();
                    final boolean firstTime = !shown;
                    UiHelper.runOnUiSafe(host, () -> {
                        host.dashboard.setKsuStatus(2, firstTime ? "请授予本软件root权限" : "没有 root 权限");
                        host.setDaemonSwitchDisplay(false);
                        // 1.0.117：守护进程没起来时设置页徽标也纠成“已退出”，
                        // 别让它停在布局默认的“运行中”。
                        host.setSettingsDaemon(false, host.rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : host.rootDir, "");
                        if (firstTime) {
                            showStatus("请授予本软件root权限", true);
                        }
                    });
                } else {
                    UiHelper.runOnUiSafe(host, () -> {
                        host.dashboard.setKsuStatus(2, "守护进程没起来");
                        host.setDaemonSwitchDisplay(false);
                        host.setSettingsDaemon(false, host.rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : host.rootDir, "");
                        showStatus("守护进程起不来：" + msg, true);
                    });
                }
            } finally {
                host.bootstrapping = false;
                // A7-P2-13：finally 在工作线程里，跑排队的 bootstrap 须回主线程
                //（bootstrap 会碰 btnStatusAction / showStatus）。
                final boolean failed = attemptFailed[0];
                UiHelper.runOnUiSafe(host, () -> {
                    host.btnStatusAction.setEnabled(true);
                    if (host.pendingBootstrap) {
                        // J9-P2-11：在途尝试已失败时，静默路径排队的重试直接丢掉，
                        // 别背靠背再跑一轮完整 ensureDaemon；显式请求照常跑。
                        if (failed && host.pendingBootstrapSilentRetry) {
                            host.pendingBootstrap = false;
                            host.pendingBootstrapRoot = null;
                            host.pendingBootstrapSilentRetry = false;
                            return;
                        }
                        host.pendingBootstrap = false;
                        String queuedRoot = host.pendingBootstrapRoot;
                        boolean queuedQuiet = host.pendingBootstrapQuiet;
                        host.pendingBootstrapRoot = null;
                        host.pendingBootstrapSilentRetry = false;
                        bootstrap(queuedRoot, queuedQuiet);
                    }
                });
            }
        }).start();
    }
}

