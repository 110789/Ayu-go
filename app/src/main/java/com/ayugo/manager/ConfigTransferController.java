package com.ayugo.manager;

import android.app.AlertDialog;
import android.content.Intent;
import android.util.Log;
import org.json.JSONObject;


/** 配置导入导出：文件选择、读写与 config.import。经 host 回调宿主。 */
final class ConfigTransferController {
    private final MainActivity host;
    ConfigTransferController(MainActivity host) { this.host = host; }

    /** 配置导出与导入弹窗（1.0.180）：标题 + 灰色说明 + 右下蓝色
     *  文字按钮（取消 / 导出 / 导入），与全能影视备份弹窗同一套。 */
    void showExportImportDialog() {
        AlertDialog d = new AlertDialog.Builder(host)
                .setTitle("配置导出与导入")
                .setMessage("导出把服务、任务和设置存成一个文件；导入从配置文件恢复。")
                .setNegativeButton("取消", null)
                .setNeutralButton("导出", (dlg, which) -> launchExportConfig())
                .setPositiveButton("导入", (dlg, which) -> launchImportConfig())
                .create();
        UiHelper.showSolidDialog(d);
    }

    /** 弹窗里用的小按钮（bg_chip 底，48dp 高，复用 smallButton 的样式，不另造）。 */


    // ---------- 导出配置（1.0.156 新增） ----------

    /** 打开系统保存选择器，让用户挑导出位置与文件名。
     *  默认文件名带时间戳（ayu-YYYYMMDD-HHmmss.json，与旧备份同格式），
     *  免得反复导出盖掉上一份；用户可在选择器里改名。
     *  ACTION_CREATE_DOCUMENT 不用额外权限（系统选择器给临时写权限），
     *  选完在 onActivityResult 里处理。 */
    void launchExportConfig() {
        DaemonClient c = host.client;
        if (c == null) { host.toast("守护进程还没连上"); return; }
        String fileName = "ayu-" + new java.text.SimpleDateFormat(
                "yyyyMMdd-HHmmss", java.util.Locale.US).format(new java.util.Date()) + ".json";
        Intent intent = new Intent(Intent.ACTION_CREATE_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        intent.setType("application/json");
        intent.putExtra(Intent.EXTRA_TITLE, fileName);
        try {
            host.startActivityForResult(intent, host.EXPORT_CONFIG_REQ);
        } catch (Exception e) {
            host.toast("打不开保存选择器");
        }
    }

    /** 问守护进程要当前正在跑的配置（config.export，live 快照），
     *  写进用户在保存选择器里挑的 URI（"wt" 先截断，覆盖旧文件时不留尾巴）。
     *  写完 host.toast 成功/失败。 */
    void doExportConfig(android.net.Uri uri) {
        DaemonClient c = host.client;
        if (c == null) { host.toast("守护进程还没连上"); return; }
        new Thread(() -> {
            try {
                org.json.JSONObject resp = c.cmdFull("config.export", null);
                org.json.JSONObject cfg = resp.optJSONObject("data");
                if (cfg == null) throw new Exception("守护进程没有返回配置");
                try (java.io.OutputStream out = host.getContentResolver().openOutputStream(uri, "wt")) {
                    if (out == null) throw new Exception("打不开保存位置");
                    out.write(cfg.toString(2).getBytes("UTF-8"));
                }
                UiHelper.runOnUiSafe(host, () -> host.toast("已导出配置"));
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> host.toast("导出失败：" + e.getMessage()));
            }
        }).start();
    }

    // ---------- 导入配置（1.0.153 起合进“配置导出与导入”弹窗） ----------

    /** 打开系统文件选择器，让用户挑一份 .json 配置文件。ACTION_OPEN_DOCUMENT
     *  不用额外权限（系统选择器给临时读权限），选完在 onActivityResult 里处理。 */
    void launchImportConfig() {
        DaemonClient c = host.client;
        if (c == null) { host.toast("守护进程还没连上"); return; }
        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        intent.setType("application/json");
        intent.putExtra(Intent.EXTRA_MIME_TYPES, new String[]{"application/json", "text/plain"});
        try {
            host.startActivityForResult(intent, host.IMPORT_CONFIG_REQ);
        } catch (Exception e) {
            host.toast("打不开文件选择器");
        }
    }

    boolean handleActivityResult(int requestCode, int resultCode, Intent data) {
        if (requestCode == host.UNKNOWN_APP_SOURCES_REQ) {
            // 在线更新（1.0.158）：从“安装未知应用”设置页回来；已允许就继续装，
            // 没开就取消这次更新（下次点更新会重新下载）。
            if (host.getPackageManager().canRequestPackageInstalls()
                    && host.pendingUpdateApk != null && host.pendingUpdateApk.exists()) {
                host.appUpdate.doInstallUpdate(host.pendingUpdateApk);
            } else {
                host.toast("没有允许安装未知应用，更新已取消");
            }
            host.pendingUpdateApk = null;
            return true;
        }
        if (requestCode != host.IMPORT_CONFIG_REQ && requestCode != host.EXPORT_CONFIG_REQ) return false;
        if (resultCode != host.RESULT_OK || data == null || data.getData() == null) return true;
        final android.net.Uri uri = data.getData();
        if (requestCode == host.EXPORT_CONFIG_REQ) {
            doExportConfig(uri);
            return true;
        }
        new Thread(() -> {
            String content;
            try {
                content = readTextFromUri(uri);
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> host.toast(e.getMessage()));
                return;
            }
            final JSONObject cfg;
            try {
                cfg = new JSONObject(content);
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> host.toast("这个文件不是合法的配置文件"));
                return;
            }
            final String fileName = displayNameOfUri(uri);
            UiHelper.runOnUiSafe(host, () -> confirmImportConfig(fileName, cfg));
        }).start();
            return true;
    }

    String readTextFromUri(android.net.Uri uri) throws Exception {
        try (java.io.InputStream in = host.getContentResolver().openInputStream(uri);
             java.io.ByteArrayOutputStream out = new java.io.ByteArrayOutputStream()) {
            if (in == null) throw new Exception("读不到这个文件");
            byte[] buf = new byte[65536];
            int n;
            long total = 0;
            while ((n = in.read(buf)) > 0) {
                total += n;
                if (total > (1 << 20)) throw new Exception("配置文件超过 1MB，导入不了");
                out.write(buf, 0, n);
            }
            return out.toString("UTF-8");
        } catch (Exception e) {
            if (e.getMessage() != null && e.getMessage().startsWith("配置文件超过")) throw e;
            Log.w(host.TAG, "读导入文件失败", e);
            throw new Exception("读不到这个文件");
        }
    }

    /** content:// URI 的显示文件名（OpenableColumns.DISPLAY_NAME）；
     *  查不到时用“这份配置”兜底。 */
    String displayNameOfUri(android.net.Uri uri) {
        try (android.database.Cursor c = host.getContentResolver().query(uri,
                new String[]{android.provider.OpenableColumns.DISPLAY_NAME},
                null, null, null)) {
            if (c != null && c.moveToFirst()) {
                String name = c.getString(0);
                if (name != null && !name.isEmpty()) return name;
            }
        } catch (Exception e) {
            Log.w(host.TAG, "读导入文件名失败", e);
        }
        return "这份配置";
    }

    /** 导入确认：写明会覆盖当前配置。导入完刷新报告（配置可能变了）。
     *  与其它弹窗同走 UiHelper.showSolidDialog 实底。 */
    void confirmImportConfig(String fileName, JSONObject cfg) {
        AlertDialog d = new AlertDialog.Builder(host)
                .setMessage("导入" + fileName + "会覆盖当前配置，确定导入吗？")
                .setPositiveButton("导入", (dlg, w) -> doImportConfig(cfg))
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
    }

    /** 发给守护进程 config.import：守护进程先校验、再归一化（缺/旧的
     *  storage_layout/storage_dir 按当前 Root 补全）、替换 ayu.json 并重载；
     *  不合法时守护进程拒绝，当前配置不动（见 Go 侧 importConfig）。 */
    void doImportConfig(JSONObject cfg) {
        DaemonClient c = host.client;
        if (c == null) { host.toast("守护进程还没连上"); return; }
        new Thread(() -> {
            try {
                c.cmdData("config.import", cfg);
                UiHelper.runOnUiSafe(host, () -> {
                    host.toast("已导入配置");
                    host.serviceStatus.refreshReport(false);
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host, () -> host.toast("失败：" + e.getMessage()));
            }
        }).start();
    }


}
