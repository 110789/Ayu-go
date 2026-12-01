package com.ayugo.manager;

import android.app.Activity;
import android.os.Bundle;
import android.widget.TextView;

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
        findViewById(R.id.btn_close_log).setOnClickListener(v -> finish());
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
}
