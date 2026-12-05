package com.ayugo.manager;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.os.Bundle;
import android.widget.TextView;
import android.widget.Toast;

/** 日志查看：root 读日志文件后 300 行显示出来。 */
public class LogActivity extends Activity {

    private String path;
    private TextView logBody;
    private int loadSeq = 0; // J-P2-4：刷新序号，只让最新一次 load 的结果 setText

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        UiHelper.applyTheme(this);
        setContentView(R.layout.activity_log);
        UiHelper.setupEdgeToEdge(this);
        UiHelper.applyInsets(findViewById(R.id.root_layout));


        String title = getIntent().getStringExtra("title");
        path = getIntent().getStringExtra("path");
        ((TextView) findViewById(R.id.log_title)).setText("日志 · " + (title == null ? "" : title));
        logBody = findViewById(R.id.log_body);

        findViewById(R.id.btn_refresh_log).setOnClickListener(v -> load());
        findViewById(R.id.btn_clear_log).setOnClickListener(v -> confirmClear());
        findViewById(R.id.btn_close_log).setOnClickListener(v -> finish());
        findViewById(R.id.btn_copy_all_log).setOnClickListener(v -> copyAll());
        // 1.0.167：日志文本可选中（见 activity_log.xml 的 textIsSelectable）。
        // 点按放光标、长按选词，拖动手柄选任意范围，浮动菜单里有全选/复制；
        // 拖动仍由外层 ScrollView 接走滚动，这里不拦触摸事件，所以滚动不受影响。
        load();
    }

    private void load() {
        logBody.setText("加载中…");
        final int seq = ++loadSeq;
        new Thread(() -> {
            final String text = DaemonManager.tailLog(path, 300);
            UiHelper.runOnUiSafe(this, () -> { if (seq == loadSeq) logBody.setText(text); });
        }).start();
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }

    /** 1.0.167：复制全部日志文本。 */
    private void copyAll() {
        CharSequence text = logBody.getText();
        if (text == null || text.length() == 0) {
            toast("没有可复制的内容");
            return;
        }
        copyToClipboard(text.toString());
    }

    private void copyToClipboard(String s) {
        ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
        if (cm == null) return;
        cm.setPrimaryClip(ClipData.newPlainText("ayu-log", s));
        toast("已复制");
    }

    /** 1.0.120：清空日志先确认——清空不可恢复。确认后 root 下 truncate -s 0；
     * 守护进程 openLogFile 是 O_APPEND 写，服务跑着时截断也安全，新写的内容
     * 落在截断后的新尾巴上。 */
    private void confirmClear() {
        AlertDialog dlg = new AlertDialog.Builder(LogActivity.this)
                .setMessage("确定要清空这份日志吗？清空后以前的内容就看不到了。")
                .setPositiveButton("清空", (d, w) -> doClear())
                .setNegativeButton("取消", null)
                .create();
        UiHelper.blurBehind(LogActivity.this, dlg);
        if (dlg.getWindow() != null) dlg.getWindow().setBackgroundDrawableResource(R.drawable.bg_glass_dialog);
        dlg.show();
    }

    private void doClear() {
        if (path == null || path.isEmpty()) {
            toast("没有可清空的日志");
            return;
        }
        final String p = path;
        new Thread(() -> {
            // truncate 没输出：成功返回 ""，失败（文件不存在、无 root 等）返回 null。
            String out = DaemonManager.runSu("truncate -s 0 " + DaemonManager.shellQuote(p), 10);
            UiHelper.runOnUiSafe(this, () -> {
                if (out == null) {
                    toast("没有可清空的日志");
                } else {
                    toast("已清空");
                    load();
                }
            });
        }).start();
    }
}
