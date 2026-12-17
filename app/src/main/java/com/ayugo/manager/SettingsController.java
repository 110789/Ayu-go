package com.ayugo.manager;

import android.app.AlertDialog;
import android.view.Gravity;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.TextView;
import org.json.JSONObject;


/** 设置页操作：管理目录、开机自启、监督间隔、日志清理、检查更新、配置导入导出。
 *  经 host 回调 MainActivity 的共享状态与页面协调，不持有其他控制器。 */
final class SettingsController {
    private final MainActivity host;

    SettingsController(MainActivity host) { this.host = host; }

    /** 1.0.138：管理目录弹窗（Miuix 的做法：行 + 弹窗，输入框不再摆在页上）。
     *  1.0.144：原“配置目录”行已合并进管理目录行，弹窗标题跟着改成“管理目录”。
     *  输入框预填当前目录；“自动探测”把探测到的旧目录填进输入框（不关弹窗）；
     *  “切换到这个目录”走 saveDir（校验 + 新建确认 + 切换，全是旧逻辑）。 */
    void showDirDialog() {
        final EditText et = new EditText(host);
        UiHelper.styleDialogInput(et);
        et.setText(host.rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : host.rootDir);
        et.setSingleLine(true);
        et.setInputType(android.text.InputType.TYPE_CLASS_TEXT
                | android.text.InputType.TYPE_TEXT_VARIATION_URI);
        et.setLayoutParams(new android.widget.FrameLayout.LayoutParams(
                android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                android.widget.FrameLayout.LayoutParams.WRAP_CONTENT));
        android.widget.FrameLayout container = new android.widget.FrameLayout(host);
        int pad = host.dp(20);
        container.setPadding(pad, host.dp(8), pad, 0);
        container.addView(et);
        AlertDialog d = new AlertDialog.Builder(host)
                .setTitle("管理目录")
                .setView(container)
                .setPositiveButton("切换到这个目录", null)
                .setNeutralButton("自动探测", null)
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
        // 校验失败不关弹窗（输入还在，用户改完再点）；校验过了才关。
        android.widget.Button positive = d.getButton(AlertDialog.BUTTON_POSITIVE);
        if (positive != null) positive.setOnClickListener(v -> {
            if (saveDir(et.getText().toString().trim())) d.dismiss();
        });
        // 自动探测：中性按钮默认点一下就关弹窗，要自己接管点击——探测到就填进输入框，不关弹窗。
        android.widget.Button neutral = d.getButton(AlertDialog.BUTTON_NEUTRAL);
        if (neutral != null) neutral.setOnClickListener(v -> probeDir(et));
    }

    /** 自动探测旧的配置目录，填进给定的输入框（1.0.138：弹窗版 probeDir）。 */
    void probeDir(final EditText et) {
        new Thread(() -> {
            String found = DaemonManager.probeRoot(host);
            UiHelper.runOnUiSafe(host, () -> {
                if (found == null || found.isEmpty()) {
                    host.toast("没找到旧的管理目录，请手动填");
                } else {
                    et.setText(found);
                    host.toast("已填入：" + found);
                }
            });
        }).start();
    }

    /** 校验通过、已开始检查返回 true（弹窗可关）；校验失败返回 false，
     *  弹窗不关、输入保留。 */
    boolean saveDir(String rawDir) {
        if (rawDir.isEmpty() || !rawDir.startsWith("/")) {
            host.toast("请填写绝对目录，比如 /data/local/tmp/My files");
            return false;
        }
        // 规范化：合并重复斜杠、去掉 "." 段与尾斜杠；".." 段一律拒绝——
        // 带 .. 的路径实际落点和写出来的不一样，管理目录不许这么绕。
        StringBuilder nb = new StringBuilder();
        for (String part : rawDir.split("/")) {
            if (part.isEmpty() || ".".equals(part)) continue;
            if ("..".equals(part)) {
                host.toast("管理目录不能含 ..");
                return false;
            }
            nb.append('/').append(part);
        }
        final String dir = nb.length() == 0 ? "/" : nb.toString();
        // A6-P2-9：目录名里的控制字符（换行/制表符等）既没被手拼 JSON
        // 转义、写出的 .last-dir 文件会是非法 JSON，开机自启静默失效；
        // 这里直接拒绝，host.seedBootSelection 再用 JSONObject 生成，双保险。
        for (int i = 0; i < dir.length(); i++) {
            if (Character.isISOControl(dir.charAt(i))) {
                host.toast("目录名不能含控制字符");
                return false;
            }
        }
        // "/" 与只有一级的目录不接受：根目录可写时守护进程会在 / 写 ayu.json、
        // 日志与运行状态；配置目录至少要两级。
        int depth = 0;
        for (String part : dir.split("/")) if (!part.isEmpty()) depth++;
        if (depth < 2) {
            host.toast("管理目录至少要两级，比如 /data/user_de/0/com.ayugo.manager/Ayu-go-app");
            return false;
        }
        if (dir.equals(DaemonManager.stripSlash(host.rootDir))) {
            host.toast("已经是这个目录了");
            return false;
        }
        host.event.showStatus("正在检查 " + dir + "…", false);
        new Thread(() -> {
            try {
                // 先校验目标目录再动旧守护进程：不存在、不可写时直接提示，不动旧守护进程。
                String probe = DaemonManager.runSu("test -d " + DaemonManager.shellQuote(dir)
                        + " && echo DIR; test -w " + DaemonManager.shellQuote(dir) + " && echo WRITABLE; true", 5);
                boolean exists = probe != null && probe.contains("DIR");
                boolean writable = exists && probe.contains("WRITABLE");
                if (exists && !writable) {
                    UiHelper.runOnUiSafe(host, () -> {
                        host.event.hideStatus();
                        host.toast("目标目录不可写，请检查路径");
                    });
                    return;
                }
                if (!exists) {
                    // 新目录：问一句再动手，避免手误把配置切到错地方
                    UiHelper.runOnUiSafe(host, () -> {
                        host.event.hideStatus();
                        AlertDialog d = new AlertDialog.Builder(host)
                                .setMessage("目录 " + dir + " 不存在，是否新建并切换过去？新建后是空配置，原来的服务要重新添加。")
                                .setPositiveButton("新建并切换", (dlg, w) -> doSaveDir(dir))
                                .setNegativeButton("取消", null)
                                .create();
                        UiHelper.showSolidDialog(d);
                    });
                    return;
                }
                doSaveDir(dir);
            } catch (Exception e) {
                // A7-P2-12：检查失败无条件提示——用户主动点了保存，状态条消失后
                // 不能静默。root 提示只弹一次的规则管的是授权弹窗，不管这条失败反馈。
                UiHelper.runOnUiSafe(host, () -> {
                    host.event.hideStatus();
                    host.toast("检查失败，请重试");
                });
            }
        }).start();
        return true;
    }

    /** 真正执行切换：建目标目录 → 停旧守护进程 → 换目录 → 重写开机脚本 → 重新拉起。
     * 新目录由 bootstrap(dir) 显式传进去，成功后它自己会把 root_dir 写进偏好；
     * 这里不提前写，失败了不留脏偏好，下次启动还用旧目录。 */
    private final java.util.concurrent.atomic.AtomicBoolean dirSwitchBusy =
            new java.util.concurrent.atomic.AtomicBoolean(false);

    void doSaveDir(String dir) {
        // 1.0.221：切目录防重入，连点不再并发 quit/kill/bootstrap 抢写开机脚本。
        if (!dirSwitchBusy.compareAndSet(false, true)) {
            UiHelper.runOnUiSafe(host, () -> host.toast("正在切换目录，请稍候"));
            return;
        }
        // P0-1：doSaveDir 可能从 saveDir 的工作线程调进来，视图只能在主线程碰，
        // 直接 showStatus 会抛 CalledFromWrongThreadException 让目录切换失败。
        UiHelper.runOnUiSafe(host, () -> host.event.showStatus("正在切换到 " + dir + "…", false));
        new Thread(() -> {
          try {
            try {
                // 先建好目标目录并确认可写，建不出来就别动旧守护进程。
                if (DaemonManager.runSu("mkdir -p " + DaemonManager.shellQuote(dir)
                        + " && test -w " + DaemonManager.shellQuote(dir) + " && echo OK", 5) == null) {
                    UiHelper.runOnUiSafe(host, () -> {
                        host.event.showStatus("目录 " + dir + " 建不出来或不可写，这次先不切", true);
                        host.toast("目标目录建不出来或不可写");
                    });
                    return;
                }
                // J5-P2-5：host.rootDir 为空时不能拿它去停守护进程——findDaemonProc("")
                // 以前会回退到 ps 里第一个进程，可能停错别的目录的守护进程。
                // 先 probeRoot() 确认当前目录，确认不了就拒绝切换。
                String curRoot = host.rootDir;
                if (curRoot == null || curRoot.isEmpty()) {
                    curRoot = DaemonManager.probeRoot(host);
                    if (curRoot == null || curRoot.isEmpty()) {
                        UiHelper.runOnUiSafe(host, () -> {
                            host.event.showStatus("当前管理目录确认不了，这次先不切", true);
                            host.toast("当前管理目录确认不了，请先在设置页自动探测一次");
                        });
                        return;
                    }
                }
                // 先停掉当前守护进程，再起新目录的；停不掉就不切，怕两个守护进程同时管服务。
                DaemonClient c = host.client;
                if (c != null) {
                    try { c.cmd("quit"); } catch (Exception ignored) {}
                }
                // J5-P2-4：按 PID 等旧守护进程退出（quit 后最多 3 秒），不再 30 次
                // 全量 ps 轮询；后面按目录再查一次兜底，没死透的再走 kill。
                DaemonManager.DaemonProc old = DaemonManager.findDaemonProc(curRoot);
                if (old != null) DaemonManager.waitPidGone(old.pid, 3000);
                DaemonManager.DaemonProc leftover = DaemonManager.findDaemonProc(curRoot);
                if (leftover != null && !DaemonManager.killDaemonAndWait(leftover)) {
                    UiHelper.runOnUiSafe(host, () -> {
                        // 旧守护进程还在：App 实际上已经管不了它了，host.client 置空、开关置关，
                        // 状态条留着（带重试），别只 hideStatus + host.toast 就完了。
                        host.client = null;
                        host.setDaemonSwitch(false);
                        host.event.showStatus("旧守护进程停不掉，这次先不切，点重试可以再试一次", true);
                        host.toast("旧守护进程停不掉，这次先不切");
                    });
                    return;
                }
                host.client = null;
                // 配置目录换了，开机脚本里的 --dir 也要跟着换，不然重启后起的是旧目录
                if (DaemonManager.runSu("test -x " + host.BOOT_SCRIPT + " && echo OK", 5) != null) {
                    boolean scriptOk = host.writeBootScript(dir);
                    boolean seedOk = host.seedBootSelection(dir);
                    if (!scriptOk || !seedOk) {
                        UiHelper.runOnUiSafe(host, () -> host.toast("开机脚本没改成功，重启后仍会用旧目录拉守护进程"));
                    }
                }
                UiHelper.runOnUiSafe(host, () -> host.event.bootstrap(dir));
            } catch (Exception e) {
                // 没给 root 时不重复提示：提示只在第一次进软件时出现一次。
                boolean hasRoot = DaemonManager.hasRoot();
                UiHelper.runOnUiSafe(host, () -> {
                    host.event.showStatus("切换失败：" + e.getMessage(), true);
                    if (hasRoot) host.toast("切换失败：" + e.getMessage());
                });
            }
          } finally {
            dirSwitchBusy.set(false);
          }
        }).start();
    }


    void refreshAutostartState() {
        // 正在改开机自启时别用一轮旧读数把它推回去：等 setAutostart 自己把开关拨到最终位置。
        if (host.autostartBusy || host.autostartCheckRunning) return;
        long now = android.os.SystemClock.elapsedRealtime();
        if (now - host.lastAutostartCheckMs < 15000) return;
        host.autostartCheckRunning = true;
        new Thread(() -> {
          try {
            String out = DaemonManager.runSu(
                    "test -x " + host.BOOT_SCRIPT + " && echo SCRIPT=1 || echo SCRIPT=0; "
                    + "test -x " + DaemonManager.DE_BIN + " && echo BIN=1 || echo BIN=0", 10);
            // su 没返回是未知状态，不是“没开”：不动开关，也不把缓存写成 false。
            if (out == null) return; // 未知状态不占节流，下次进设置页可立即重查
            host.lastAutostartCheckMs = android.os.SystemClock.elapsedRealtime();
            boolean script = out.contains("SCRIPT=1");
            boolean bin = out.contains("BIN=1");
            // 开机自启开着时顺手把开机二进制同步到当前版（1.0.126：以前只在拨开关
            // 时拷，升级后 /data/local/tmp/Ayu-go 一直停在旧版，实测曾为 2.1.26）。
            // 1.0.153：工作/开机二进制是同一份 DE 文件，同步只做版本门与旧脚本重写。
            if (script) MainActivity.syncBootBinary(host);
            UiHelper.runOnUiSafe(host, () -> {
                host.prefs().edit().putBoolean("autostart_cached", script).apply();
                host.setAutostartDisplay(script);
                // 脚本在、二进制不见了是异常态：副文已去掉，改 host.toast 明说修复办法，
                // 别让开关显示已开启、开机却拉不起来还一声不吭。
                if (script && !bin) {
                    host.toast("开机脚本在，但二进制不见了，关掉再打开一次开关可以修复");
                }
            });
          } finally {
            host.autostartCheckRunning = false;
          }
        }).start();
    }

    void setAutostart(boolean enable) {
        if (host.autostartBusy) {
            // 正在操作中，这次拨动不算：开关拨回原值，别让它停在新位置误导人。
            host.setAutostartDisplay(!enable);
            return;
        }
        host.autostartBusy = true;
        // 操作期间禁用开关，免得连拨把状态拨乱；finally 里恢复。
        if (host.swAutostart != null) {
            host.swAutostart.setEnabled(false);
            // 1.0.74：禁用前先把拇指定在最终位置，不然禁用那一刻拇指停在半路、灰着显示成拖影。
            host.swAutostart.jumpDrawablesToCurrentState();
        }
        new Thread(() -> {
            try {
                // 没给 root 时不弹窗、不提示：开关悄悄弹回去就行，提示只在第一次进软件时出现一次。
                if (!DaemonManager.hasRoot()) {
                    UiHelper.runOnUiSafe(host, () -> host.setAutostartDisplay(!enable));
                    return;
                }
                if (enable) {
                    String bin = DaemonManager.extractBinary(host);
                    if (bin == null) throw new Exception("内嵌的 Ayu-go 解不出来，请重装 App");
                    // 1.0.153：解出的二进制就是 DE 开机二进制（同一份），
                    // 不再往 /tmp 拷；这里只验版本（extractBinary 已验过，
                    // 再验一次是双保险）。
                    String verOut = DaemonManager.runSu(DaemonManager.shellQuote(bin) + " version", 5);
                    if (verOut == null || !verOut.contains("Ayu-go " + DaemonManager.VERSION)) {
                        throw new Exception("解出的二进制跑不起来或版本不对");
                    }
                    String root = host.rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : host.rootDir;
                    if (!host.seedBootSelection(root)) throw new Exception("记住的目录写不进去");
                    if (!host.writeBootScript(root)) throw new Exception("/data/adb/service.d 写不进去");
                    UiHelper.runOnUiSafe(host, () -> {
                        host.prefs().edit().putBoolean("autostart_cached", true).apply();
                        host.setAutostartDisplay(true);
                        host.toast("开机自启已开启，重启手机就生效");
                    });
                } else {
                    DaemonManager.runSu("rm -f " + host.BOOT_SCRIPT, 5);
                    if (DaemonManager.runSu("test ! -e " + host.BOOT_SCRIPT + " && echo OK", 5) == null) {
                        throw new Exception("脚本删不掉");
                    }
                    UiHelper.runOnUiSafe(host, () -> {
                        host.prefs().edit().putBoolean("autostart_cached", false).apply();
                        host.setAutostartDisplay(false);
                        host.toast("开机自启已关闭");
                    });
                }
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> {
                    host.setAutostartDisplay(!enable);
                    host.toast("开机自启设置失败：" + e.getMessage());
                });
            } finally {
                UiHelper.runOnUiSafe(host, () -> {
                    host.autostartBusy = false;
                    if (host.swAutostart != null) host.swAutostart.setEnabled(true);
                });
            }
        }).start();
    }

    /** 守护进程开关关掉时：退出守护进程（服务继续跑，只是 App 不管了）。
     * 再打开开关就重新拉起。不弹确认框，随时能再打开。 */
    void quitDaemon() {
        DaemonClient c = host.client;
        if (c == null) {
            // 守护进程本来就没连上：关意图要留存，不然随后成功的 bootstrap 回调
            // 会无条件把开关推回开。
            host.daemonWanted = false;
            host.setDaemonSwitch(false);
            return;
        }
        new Thread(() -> {
            // A8-P2-8：quit 失败不能当成已退出——ping 核实一次。
            // quit 发出去了但桥丢了响应、守护进程实际已死时，ping
            // 不通，同样算死，别把已死的守护进程报成活着。
            boolean dead = false;
            // J9-P2-1：发 quit 紧贴着再查一次——线程启动后用户可能已拨回开、
            // 新 bootstrap 已复用同一个守护进程连上，旧 quit 不能杀掉它。
            if (host.daemonWanted || host.client != c) return;
            try { c.cmd("quit"); dead = true; } catch (Exception ignored) {}
            if (!dead) {
                boolean alive = false;
                try { c.ping(); alive = true; } catch (Exception ignored2) {}
                dead = !alive;
            }
            final boolean daemonDead = dead;
            UiHelper.runOnUiSafe(host, () -> {
                // 期间已经重连或换了 host.client（比如用户又把开关拨回开）：不是自己的就别动。
                if (host.client != c) return;
                if (!daemonDead) {
                    // 守护进程还活着：别谎称已退出。开关推回开（字段与
                    // 偏好一起恢复，不然下次 applyReport 又会清掉 host.client），
                    // 守护进程留待用户再拨开关重试。
                    host.daemonWanted = true;
                    host.setDaemonSwitch(true);
                    host.toast("退出失败，请重试");
                    return;
                }
                host.client = null;
                host.dashboard.setKsuStatus(2, "守护进程已退出");
                host.setDaemonSwitch(false);
                host.setSettingsDaemon(false, host.rootDir, host.lastConfigPath);
                // 1.0.60：拨开关关守护进程时不弹“守护进程已退出…”浮动提示，
                // 状态栏和设置页的状态文字已经说明了。
            });
        }).start();
    }

    /** 监督间隔弹窗：设置页一行，点开只设置监督间隔；
     *  条件检查间隔不再出现在界面上，保存也不再写旧 cond 字段。 */
    void showIntervalDialog() {
        android.widget.LinearLayout layout = new android.widget.LinearLayout(host);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = host.dp(20);
        layout.setPadding(pad, host.dp(8), pad, 0);
        final EditText etCheck = intervalInput(host.report != null ? host.report.checkSec : 0, "10–3600");
        layout.addView(intervalLabel("监督间隔，单位秒"));
        layout.addView(etCheck);
        AlertDialog d = new AlertDialog.Builder(host)
                .setTitle("监督间隔")
                .setView(layout)
                .setPositiveButton("保存", null)
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
        // 校验失败不关弹窗，输入保留改完再保存。
        android.widget.Button positive = d.getButton(AlertDialog.BUTTON_POSITIVE);
        if (positive != null) positive.setOnClickListener(v -> {
            if (saveInterval(etCheck.getText().toString().trim())) d.dismiss();
        });
    }

    android.widget.TextView intervalLabel(String text) {
        android.widget.TextView tv = new android.widget.TextView(host);
        tv.setText(text);
        tv.setTextSize(16);
        tv.setTextColor(host.getColor(R.color.text_primary));
        return tv;
    }

    EditText intervalInput(int sec, String hint) {
        final EditText et = new EditText(host);
        UiHelper.styleDialogInput(et);
        // 没连上守护进程时不知道当前间隔，留空不瞎填。
        et.setText(sec > 0 ? String.valueOf(sec) : "");
        et.setHint(hint);
        et.setSingleLine(true);
        et.setInputType(android.text.InputType.TYPE_CLASS_NUMBER);
        return et;
    }

    /** 只校验、保存监督间隔（10–3600 秒）；旧 cond 字段不再从界面写。
     *  校验通过、已发出保存返回 true；校验失败/没连上返回 false，弹窗不关。 */
    boolean saveInterval(String check) {
        int nCheck;
        try {
            nCheck = Integer.parseInt(check);
        } catch (Exception e) { host.toast("请输入数字"); return false; }
        if (nCheck < 10 || nCheck > 3600) { host.toast("监督间隔只能是 10-3600 秒"); return false; }
        DaemonClient c = host.client;
        if (c == null) { host.toast("守护进程还没连上"); return false; }
        new Thread(() -> {
            try {
                c.cmd("sched.check", String.valueOf(nCheck));
                UiHelper.runOnUiSafe(host, () -> {
                    host.toast("已保存");
                    host.serviceStatus.refreshReport(false);
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> {
                    host.toast("失败：" + e.getMessage());
                    host.serviceStatus.refreshReport(false);
                });
            }
        }).start();
        return true;
    }

    // ============ 1.0.144：三行新功能（日志自动清理 / 检查更新 / 配置导出与导入） ============

    /** 日志自动清理弹窗：已开启/已关闭 pill（点行切换）+ 自定义天数。
     *  状态与天数预填报告里的当前设定；没连上守护进程时按守护进程默认（开、30 天）填。
     *  保存走 logs.cleanup.set；“立即清理一次”走 logs.cleanup，不看开关状态。 */
    void showLogCleanupDialog() {
        android.widget.LinearLayout layout = new android.widget.LinearLayout(host);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = host.dp(20);
        layout.setPadding(pad, host.dp(8), pad, 0);
        // 状态行：标题 + pill，点整行切换。
        android.widget.LinearLayout swRow = new android.widget.LinearLayout(host);
        swRow.setOrientation(android.widget.LinearLayout.HORIZONTAL);
        swRow.setGravity(android.view.Gravity.CENTER_VERTICAL);
        swRow.setClickable(true);
        swRow.setFocusable(true);
        swRow.setPadding(0, host.dp(10), 0, host.dp(10));
        android.widget.TextView swLabel = new android.widget.TextView(host);
        swLabel.setText("自动清理");
        swLabel.setTextSize(16);
        swLabel.setTextColor(host.getColor(R.color.text_primary));
        swRow.addView(swLabel, new android.widget.LinearLayout.LayoutParams(0,
                android.widget.LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        final boolean[] cleanupOn = {host.report != null ? host.report.logCleanupEnabled : true};
        final TextView pill = new TextView(host);
        pill.setTextSize(14);
        pill.setPadding(host.dp(14), host.dp(6), host.dp(14), host.dp(6));
        host.dashboard.updatePill(pill, cleanupOn[0]);
        swRow.addView(pill);
        swRow.setOnClickListener(v -> {
            cleanupOn[0] = !cleanupOn[0];
            host.dashboard.updatePill(pill, cleanupOn[0]);
        });
        layout.addView(swRow);
        // 自定义天数行。
        android.widget.TextView daysLabel = new android.widget.TextView(host);
        daysLabel.setText("自定义天数");
        daysLabel.setTextSize(16);
        daysLabel.setTextColor(host.getColor(R.color.text_primary));
        android.widget.LinearLayout.LayoutParams daysLabelLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.MATCH_PARENT,
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT);
        daysLabelLp.topMargin = host.dp(16);
        layout.addView(daysLabel, daysLabelLp);
        final EditText et = new EditText(host);
        UiHelper.styleDialogInput(et);
        et.setText(host.report != null ? String.valueOf(host.report.logCleanupDays) : "30");
        et.setHint("1–365");
        et.setSingleLine(true);
        et.setInputType(android.text.InputType.TYPE_CLASS_NUMBER);
        layout.addView(et);
        AlertDialog d = new AlertDialog.Builder(host)
                .setTitle("日志自动清理")
                .setView(layout)
                .setPositiveButton("保存", null)
                .setNeutralButton("立即清理一次", null)
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
        // 校验失败不关弹窗，输入保留改完再保存。
        android.widget.Button positive = d.getButton(AlertDialog.BUTTON_POSITIVE);
        if (positive != null) positive.setOnClickListener(v -> {
            if (saveLogCleanup(cleanupOn[0], et.getText().toString().trim())) d.dismiss();
        });
        // “立即清理一次”是中性按钮，默认点一下就关弹窗，要自己接管点击——
        // 清完只弹“已清理”，不关弹窗（用户可能还要改天数保存）。
        android.widget.Button neutral = d.getButton(AlertDialog.BUTTON_NEUTRAL);
        if (neutral != null) neutral.setOnClickListener(v -> cleanupLogsNow());
    }

    /** 日志清理设定保存（校验 1–365 天；守护进程侧同款校验，App 先拦一次）。
     *  校验通过、已发出保存返回 true；校验失败/没连上返回 false，弹窗不关。 */
    boolean saveLogCleanup(boolean enabled, String v) {
        int n;
        try { n = Integer.parseInt(v); } catch (Exception e) { host.toast("请输入天数"); return false; }
        if (n < 1 || n > 365) { host.toast("天数只能是 1-365 天"); return false; }
        DaemonClient c = host.client;
        if (c == null) { host.toast("守护进程还没连上"); return false; }
        new Thread(() -> {
            try {
                org.json.JSONObject data = new org.json.JSONObject();
                data.put("enabled", enabled);
                data.put("days", n);
                c.cmdData("logs.cleanup.set", data);
                UiHelper.runOnUiSafe(host, () -> {
                    host.toast("已保存");
                    host.serviceStatus.refreshReport(false);
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> host.toast("失败：" + e.getMessage()));
            }
        }).start();
        return true;
    }

    /** 立即清理一次：不看开关状态，按守护进程返回的结果弹真实提示。
     *  1.0.145：原来不管返回什么都弹“已清理”，删 0 个时跟失败没区别、看着像没效果；
     *  现在删掉或截断了文件就报个数，一个都没动就明说“没有可清理的日志”。 */
    void cleanupLogsNow() {
        DaemonClient c = host.client;
        if (c == null) { host.toast("守护进程还没连上"); return; }
        new Thread(() -> {
            try {
                org.json.JSONObject resp = c.cmdFull("logs.cleanup", null);
                org.json.JSONObject data = resp.optJSONObject("data");
                int n = 0;
                if (data != null) n = data.optInt("deleted", 0) + data.optInt("truncated", 0);
                final String msg = n > 0 ? "已清理 " + n + " 个文件" : "没有可清理的日志";
                UiHelper.runOnUiSafe(host, () -> {
                    host.toast(msg);
                    host.serviceStatus.refreshReport(false);
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> host.toast("失败：" + e.getMessage()));
            }
        }).start();
    }

}
