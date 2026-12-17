package com.ayugo.manager;

import android.app.AlertDialog;
import android.content.Intent;
import android.view.View;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;
import org.json.JSONObject;


/** 检查更新：查最新版、下载与安装。经 host 回调宿主。 */
final class AppUpdateController {
    private final MainActivity host;
    private boolean checkBusy = false;
    private boolean downloadBusy = false;
    AppUpdateController(MainActivity host) { this.host = host; }

    /** 检查更新弹窗：先显示“正在检查…”，后台查 GitHub 最新 Release 再换文案。
     *  有新版且没被忽略时关掉本弹窗、改弹更新弹窗（更新 / 忽略）；已是最新、
     *  被忽略过、失败都只在本弹窗里换一行文案。没下到 APK 地址时退回旧的
     *  [查看]（浏览器打开 release 页），不让更新卡住。 */
    void showCheckUpdateDialog() {
        if (checkBusy) return; // 连点不叠弹窗、不起多条检查线程
        checkBusy = true;
        android.widget.LinearLayout layout = new android.widget.LinearLayout(host);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = host.dp(20);
        layout.setPadding(pad, host.dp(12), pad, host.dp(4));
        final android.widget.TextView tv = new android.widget.TextView(host);
        tv.setText("正在检查…");
        tv.setTextSize(16);
        tv.setTextColor(host.getColor(R.color.text_primary));
        layout.addView(tv);
        final android.widget.Button viewBtn = host.chipButton("查看", null);
        viewBtn.setVisibility(android.view.View.GONE);
        android.widget.LinearLayout.LayoutParams btnLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT,
                        host.dp(48));
        btnLp.topMargin = host.dp(12);
        viewBtn.setLayoutParams(btnLp);
        layout.addView(viewBtn);
        final AlertDialog d = new AlertDialog.Builder(host)
                .setTitle("检查更新")
                .setView(layout)
                .setNegativeButton("关闭", null)
                .create();
        d.setOnDismissListener(x -> checkBusy = false);
        UiHelper.showSolidDialog(d);
        new Thread(() -> {
            String result = null;
            String tag = null;
            String url = null;
            String apkUrl = null;
            String err = null;
            try {
                org.json.JSONObject latest = fetchLatestRelease();
                tag = latest.optString("tag_name", "").trim();
                if (tag.startsWith("v") || tag.startsWith("V")) tag = tag.substring(1);
                String cur = currentAppVersion();
                if (tag.isEmpty() || cur.isEmpty()) {
                    err = "没读到版本号";
                } else if (UpdateVersion.isNewerVersion(tag, cur)) {
                    if (tag.equals(host.prefs().getString(host.IGNORED_UPDATE_KEY, ""))) {
                        // 忽略过的版：不再弹更新提示，按已是最新处理。
                        result = "已是最新版本 " + cur;
                    } else {
                        result = "发现新版本 " + tag;
                        url = latest.optString("html_url", "");
                        apkUrl = UpdateVersion.apkAssetUrl(latest);
                    }
                } else {
                    // 远端版本反而旧（比如装了测试版）：按已是最新处理，别误导用户降级。
                    result = "已是最新版本 " + cur;
                }
            } catch (Exception e) {
                err = e.getMessage();
            }
            final String fResult = result;
            final String fTag = tag;
            final String fUrl = url;
            final String fApkUrl = apkUrl;
            final String fErr = err;
            UiHelper.runOnUiSafe(host, () -> {
                if (!d.isShowing()) return;
                if (fErr != null) {
                    tv.setText("检查失败，请检查网络");
                } else if (fApkUrl != null && !fApkUrl.isEmpty()) {
                    d.dismiss();
                    showUpdateDialog(fTag, fApkUrl);
                } else {
                    tv.setText(fResult);
                    if (fUrl != null && !fUrl.isEmpty()) {
                        viewBtn.setVisibility(android.view.View.VISIBLE);
                        viewBtn.setOnClickListener(v -> {
                            d.dismiss();
                            openExternal(fUrl);
                        });
                    }
                }
            });
        }).start();
    }

    /** 在线更新弹窗（1.0.158）：标题 + 一行短文案，更新 / 忽略两个同色按钮并排。
     *  更新：下载 APK 再走 PackageInstaller 安装；忽略：记下这个版本，下次不再提示。 */
    void showUpdateDialog(final String tag, final String apkUrl) {
        android.widget.LinearLayout layout = new android.widget.LinearLayout(host);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = host.dp(20);
        layout.setPadding(pad, host.dp(8), pad, host.dp(4));
        android.widget.TextView tv = new android.widget.TextView(host);
        tv.setText("是否下载并安装更新？");
        tv.setTextSize(16);
        tv.setTextColor(host.getColor(R.color.text_primary));
        layout.addView(tv);
        android.widget.Button updateBtn = host.chipButton("更新", null);
        android.widget.Button ignoreBtn = host.chipButton("忽略", null);
        android.widget.LinearLayout btnRow = new android.widget.LinearLayout(host);
        btnRow.setOrientation(android.widget.LinearLayout.HORIZONTAL);
        android.widget.LinearLayout.LayoutParams updateLp =
                new android.widget.LinearLayout.LayoutParams(0, host.dp(48), 1);
        updateLp.rightMargin = host.dp(6);
        updateBtn.setLayoutParams(updateLp);
        android.widget.LinearLayout.LayoutParams ignoreLp =
                new android.widget.LinearLayout.LayoutParams(0, host.dp(48), 1);
        ignoreLp.leftMargin = host.dp(6);
        ignoreBtn.setLayoutParams(ignoreLp);
        btnRow.addView(updateBtn);
        btnRow.addView(ignoreBtn);
        android.widget.LinearLayout.LayoutParams rowLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.MATCH_PARENT,
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT);
        rowLp.topMargin = host.dp(12);
        btnRow.setLayoutParams(rowLp);
        layout.addView(btnRow);
        final AlertDialog d = new AlertDialog.Builder(host)
                .setTitle("发现新版本 v" + tag)
                .setView(layout)
                .create();
        updateBtn.setOnClickListener(v -> {
            d.dismiss();
            startUpdateDownload(tag, apkUrl);
        });
        ignoreBtn.setOnClickListener(v -> {
            host.prefs().edit().putString(host.IGNORED_UPDATE_KEY, tag).apply();
            d.dismiss();
            host.toast("已忽略 v" + tag);
        });
        UiHelper.showSolidDialog(d);
    }

    /** 下载新版 APK（1.0.158）：HttpURLConnection 拉 browser_download_url
     *  （GitHub 会 302 到文件直链，默认跟随跳转），存到 App 缓存目录；
     *  进度条 + 百分比，取消就断开并删掉未下完的文件。下完走安装。 */
    void startUpdateDownload(final String tag, final String apkUrl) {
        if (downloadBusy) return; // 两条下载同写一个 APK 会互相截断
        downloadBusy = true;
        final java.io.File apkFile = new java.io.File(host.getCacheDir(), host.UPDATE_APK_NAME);
        android.widget.LinearLayout layout = new android.widget.LinearLayout(host);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = host.dp(20);
        layout.setPadding(pad, host.dp(12), pad, host.dp(4));
        final android.widget.TextView tv = new android.widget.TextView(host);
        tv.setText("正在下载 v" + tag + "…");
        tv.setTextSize(16);
        tv.setTextColor(host.getColor(R.color.text_primary));
        layout.addView(tv);
        final android.widget.ProgressBar bar = new android.widget.ProgressBar(
                host, null, android.R.attr.progressBarStyleHorizontal);
        bar.setMax(100);
        android.widget.LinearLayout.LayoutParams barLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.MATCH_PARENT, host.dp(6));
        barLp.topMargin = host.dp(12);
        bar.setLayoutParams(barLp);
        layout.addView(bar);
        final android.widget.Button cancelBtn = host.chipButton("取消", null);
        android.widget.LinearLayout.LayoutParams cancelLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT, host.dp(48));
        cancelLp.topMargin = host.dp(12);
        cancelBtn.setLayoutParams(cancelLp);
        layout.addView(cancelBtn);
        final AlertDialog d = new AlertDialog.Builder(host)
                .setTitle("下载更新")
                .setView(layout)
                .setCancelable(false)
                .create();
        final java.net.HttpURLConnection[] connHolder = new java.net.HttpURLConnection[1];
        // UI 线程写、下载线程读：用 AtomicBoolean 保证可见性
        // （boolean[] 数组元素没有 volatile 语义，取消可能迟迟不被看见）。
        final java.util.concurrent.atomic.AtomicBoolean cancelled =
                new java.util.concurrent.atomic.AtomicBoolean(false);
        cancelBtn.setOnClickListener(v -> {
            downloadBusy = false;
            cancelled.set(true);
            if (connHolder[0] != null) connHolder[0].disconnect();
            d.dismiss();
            apkFile.delete();
            host.toast("已取消下载");
        });
        UiHelper.showSolidDialog(d);
        new Thread(() -> {
            try {
                if (apkUrl == null || !apkUrl.startsWith("https://")) {
                    throw new Exception("下载地址不是 https");
                }
                java.net.URL url = new java.net.URL(apkUrl);
                java.net.HttpURLConnection c = (java.net.HttpURLConnection) url.openConnection();
                connHolder[0] = c;
                c.setConnectTimeout(15000);
                c.setReadTimeout(30000);
                c.setRequestMethod("GET");
                c.setInstanceFollowRedirects(true);
                c.setRequestProperty("User-Agent", "Ayu-go");
                int code = c.getResponseCode();
                if (code != 200) throw new Exception("下载返回 " + code);
                long total = c.getContentLengthLong();
                long done = 0;
                final int[] lastPct = new int[]{-1};
                try (java.io.InputStream in = c.getInputStream();
                     java.io.FileOutputStream out = new java.io.FileOutputStream(apkFile)) {
                    byte[] buf = new byte[65536];
                    int n;
                    while ((n = in.read(buf)) > 0) {
                        if (cancelled.get()) return;
                        out.write(buf, 0, n);
                        done += n;
                        if (done > (200L << 20)) throw new Exception("下载文件过大");
                        if (total > 0) {
                            final int pct = (int) Math.min(100, done * 100 / total);
                            // 百分比没变就不往主线程排回调（64KB 一块，
                            // 原来每块都排一次 setText）。
                            if (pct != lastPct[0]) {
                                lastPct[0] = pct;
                                UiHelper.runOnUiSafe(host, () -> {
                                    bar.setProgress(pct);
                                    tv.setText("正在下载 v" + tag + " " + pct + "%");
                                });
                            }
                        }
                    }
                }
                if (cancelled.get()) return;
                // 流提前结束（断网截断）时别拿半截 APK 去装。
                if (total > 0 && done != total) throw new Exception("下载不完整");
                if (done == 0) throw new Exception("下载为空");
                // 装之前核对包名与版本：资产被换/下错文件时别把
                // 别的 APK 送进安装器（系统确认界面之外再拦一道）。
                android.content.pm.PackageInfo archive =
                        host.getPackageManager().getPackageArchiveInfo(apkFile.getAbsolutePath(), 0);
                if (archive == null || !host.getPackageName().equals(archive.packageName)
                        || !tag.equals(archive.versionName)) {
                    throw new Exception("下载的安装包与版本对不上");
                }
                UiHelper.runOnUiSafe(host, () -> {
                    downloadBusy = false;
                    if (!d.isShowing()) return;
                    d.dismiss();
                    installUpdate(apkFile);
                });
            } catch (Exception e) {
                if (cancelled.get()) return;
                apkFile.delete();
                UiHelper.runOnUiSafe(host, () -> {
                    downloadBusy = false;
                    if (d.isShowing()) d.dismiss();
                    host.toast("下载失败，请检查网络");
                });
            }
        }).start();
    }

    /** 安装已下载的 APK（1.0.158）：走 PackageInstaller（系统自带安装确认界面），
     *  不用 FileProvider / 不用 AndroidX。没开“安装未知应用”时先带用户去系统
     *  设置里开，回来后再继续装。 */
    void installUpdate(java.io.File apkFile) {
        if (!host.getPackageManager().canRequestPackageInstalls()) {
            host.pendingUpdateApk = apkFile;
            host.toast("请先允许 Ayu-go 安装未知应用");
            try {
                Intent intent = new Intent(android.provider.Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES);
                intent.setData(android.net.Uri.parse("package:" + host.getPackageName()));
                host.startActivityForResult(intent, host.UNKNOWN_APP_SOURCES_REQ);
            } catch (Exception e) {
                host.toast("打不开设置页，请在系统设置里允许 Ayu-go 安装未知应用");
            }
            return;
        }
        doInstallUpdate(apkFile);
    }

    /** 把 APK 字节写进 PackageInstaller 会话并提交（1.0.158）。
     *  系统随后弹安装确认界面；结果回执到 InstallReceiver。 */
    void doInstallUpdate(final java.io.File apkFile) {
        new Thread(() -> {
            android.content.pm.PackageInstaller installer = host.getPackageManager().getPackageInstaller();
            android.content.pm.PackageInstaller.Session session = null;
            try {
                android.content.pm.PackageInstaller.SessionParams params =
                        new android.content.pm.PackageInstaller.SessionParams(
                                android.content.pm.PackageInstaller.SessionParams.MODE_FULL_INSTALL);
                int sessionId = installer.createSession(params);
                session = installer.openSession(sessionId);
                try (java.io.InputStream in = new java.io.FileInputStream(apkFile);
                     java.io.OutputStream out = session.openWrite("package", 0, apkFile.length())) {
                    byte[] buf = new byte[65536];
                    int n;
                    while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
                    session.fsync(out);
                }
                Intent intent = new Intent(host, InstallReceiver.class);
                android.app.PendingIntent pi = android.app.PendingIntent.getBroadcast(
                        host, sessionId, intent,
                        android.app.PendingIntent.FLAG_UPDATE_CURRENT | android.app.PendingIntent.FLAG_MUTABLE);
                session.commit(pi.getIntentSender());
                session.close();
                session = null;
            } catch (Exception e) {
                if (session != null) {
                    try { session.abandon(); } catch (Exception ignored) {}
                }
                UiHelper.runOnUiSafe(host, () -> host.toast("安装失败：" + e.getMessage()));
            }
        }).start();
    }

    /** 查 GitHub 最新 Release（api.github.com，INTERNET 权限早已声明）。
     *  必须带 User-Agent，否则 GitHub 直接 403。 */
    org.json.JSONObject fetchLatestRelease() throws Exception {
        java.net.URL url = new java.net.URL("https://api.github.com/repos/110789/Ayu-go/releases/latest");
        java.net.HttpURLConnection c = (java.net.HttpURLConnection) url.openConnection();
        c.setConnectTimeout(10000);
        c.setReadTimeout(15000);
        c.setRequestMethod("GET");
        c.setRequestProperty("Accept", "application/vnd.github+json");
        c.setRequestProperty("User-Agent", "Ayu-go");
        try {
            int code = c.getResponseCode();
            if (code != 200) throw new Exception("GitHub 返回 " + code);
            try (java.io.InputStream in = c.getInputStream();
                 java.io.ByteArrayOutputStream out = new java.io.ByteArrayOutputStream()) {
                byte[] buf = new byte[4096];
                int n;
                long total = 0;
                while ((n = in.read(buf)) > 0) {
                    total += n;
                    if (total > (1 << 20)) throw new Exception("GitHub 返回过大");
                    out.write(buf, 0, n);
                }
                return new org.json.JSONObject(out.toString("UTF-8"));
            }
        } finally {
            c.disconnect();
        }
    }

    String currentAppVersion() {
        try {
            String v = host.getPackageManager().getPackageInfo(host.getPackageName(), 0).versionName;
            return v == null ? "" : v;
        } catch (Exception e) {
            return "";
        }
    }

    void openExternal(String url) {
        try {
            host.startActivity(new Intent(Intent.ACTION_VIEW, android.net.Uri.parse(url)));
        } catch (Exception e) {
            host.toast("打不开浏览器：" + e.getMessage());
        }
    }

}
