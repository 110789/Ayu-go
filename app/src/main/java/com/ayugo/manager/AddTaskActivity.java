package com.ayugo.manager;

import android.app.Activity;
import android.os.Bundle;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

/** 添加定时任务：名称/标识/触发/命令/目录/超时/启用 → task.add。 */
public class AddTaskActivity extends Activity {

    private EditText etName, etId, etTrigger, etCmd, etDir, etTimeout;
    private CheckBox cbEnabled;
    private boolean editMode;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        UiHelper.applyTheme(this);
        setContentView(R.layout.activity_add_task);
        UiHelper.setupEdgeToEdge(this);
        UiHelper.applyInsets(findViewById(R.id.root_layout));


        etName = findViewById(R.id.et_name);
        etId = findViewById(R.id.et_id);
        etTrigger = findViewById(R.id.et_trigger);
        etCmd = findViewById(R.id.et_cmd);
        etDir = findViewById(R.id.et_dir);
        etTimeout = findViewById(R.id.et_timeout);
        cbEnabled = findViewById(R.id.cb_enabled);

        // 编辑模式：回填现有内容，标识是主键、改了等于新建一个任务，所以锁住不让改
        editMode = getIntent().getBooleanExtra("edit", false);
        if (editMode) {
            TextView tvTitle = findViewById(R.id.tv_title);
            if (tvTitle != null) tvTitle.setText("编辑任务");
            etName.setText(getIntent().getStringExtra("name"));
            etId.setText(getIntent().getStringExtra("id"));
            etId.setEnabled(false);
            etTrigger.setText(getIntent().getStringExtra("trigger"));
            etCmd.setText(getIntent().getStringExtra("cmd"));
            etDir.setText(getIntent().getStringExtra("dir"));
            etTimeout.setText(String.valueOf(getIntent().getIntExtra("timeout", 1800)));
            cbEnabled.setChecked(getIntent().getBooleanExtra("enabled", false));
        }

        findViewById(R.id.btn_save).setOnClickListener(v -> save());
        findViewById(R.id.btn_back).setOnClickListener(v -> finish());
    }

    private void save() {
        String name = etName.getText().toString().trim();
        String id = etId.getText().toString().trim();
        String trigger = etTrigger.getText().toString().trim();
        String cmd = etCmd.getText().toString().trim();
        if (name.isEmpty()) { toast("请填名称"); return; }
        if (id.isEmpty()) id = UiHelper.slugify(name);
        if (id.isEmpty()) id = "task-" + System.currentTimeMillis(); // 纯中文名生成不出标识时用时间戳兜底
        if (!UiHelper.validId(id)) { toast("标识只能用小写字母、数字、- 和 _，且以字母或数字开头"); return; }
        if (trigger.isEmpty() || cmd.isEmpty()) { toast("触发和命令都要填"); return; }
        String timeoutText = etTimeout.getText().toString().trim();
        int timeoutSec;
        if (timeoutText.isEmpty()) {
            timeoutSec = 1800;
        } else {
            try {
                timeoutSec = Integer.parseInt(timeoutText);
            } catch (Exception e) {
                toast("超时请填数字（秒）");
                return;
            }
            if (timeoutSec < 0 || timeoutSec > 86400) { toast("超时须在 0–86400 秒之间"); return; }
        }

        try {
            JSONObject t = new JSONObject();
            t.put("id", id);
            t.put("name", name);
            t.put("trigger", trigger);
            t.put("cmd", cmd);
            t.put("dir", etDir.getText().toString().trim());
            t.put("timeout_sec", timeoutSec);
            t.put("enabled", cbEnabled.isChecked());
            final String fid = id;
            new Thread(() -> {
                try {
                    DaemonClient c = UiHelper.clientFromPrefs(this);
                    // J-P1-6：新建时查重 id，Go 的 task.add 是 UPSERT，撞了会静默覆盖已有任务。
                    if (!editMode) {
                        JSONObject rep = c.report();
                        org.json.JSONArray tasks = rep.optJSONArray("tasks");
                        if (tasks != null) {
                            for (int i = 0; i < tasks.length(); i++) {
                                org.json.JSONObject tk = tasks.optJSONObject(i);
                                if (tk != null && fid.equals(tk.optString("id", ""))) {
                                    UiHelper.runOnUiSafe(this, () -> toast("标识「" + fid + "」已存在，换个标识再添加"));
                                    return;
                                }
                            }
                        }
                    }
                    String msg = c.cmdData("task.add", t);
                    UiHelper.runOnUiSafe(this, () -> {
                        toast(editMode ? "已保存" : (msg.isEmpty() ? "已添加任务「" + fid + "」" : msg));
                        finish();
                    });
                } catch (Exception e) {
                    UiHelper.runOnUiSafe(this, () -> toast((editMode ? "保存失败：" : "添加失败：") + e.getMessage()));
                }
            }).start();
        } catch (Exception e) {
            toast("参数错误：" + e.getMessage());
        }
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
