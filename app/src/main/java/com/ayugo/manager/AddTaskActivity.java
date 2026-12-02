package com.ayugo.manager;

import android.app.Activity;
import android.os.Bundle;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

/** 添加定时任务：名称/标识/触发/命令/目录/超时/启用 → task.add。 */
public class AddTaskActivity extends Activity {

    private EditText etName, etId, etTrigger, etCmd, etDir, etTimeout;
    private CheckBox cbEnabled;
    private Button btnSave;
    private boolean saving = false; // J9-P2-6：连点“保存任务”会发两次 task.add（同 AddServiceActivity 的 guard）
    private boolean editMode;
    // 图标选择器（1.0.130 起，与服务共用 IconPicker 网格对话框）：""=自动，"none"=无图标，其余是内置图标名或 "letter"。
    private String selectedIcon = "";
    private android.widget.FrameLayout iconPreview; // 当前图标预览块（48dp，方向 A）
    private TextView iconLabel; // 当前图标的文字说明（自动/首字母/无/图标名）

    @Override
    protected void onSaveInstanceState(Bundle outState) {
        super.onSaveInstanceState(outState);
        outState.putString("selectedIcon", selectedIcon); // 重建后别被 Intent 旧值盖掉（同 AddServiceActivity）
    }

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
            selectedIcon = getIntent().getStringExtra("icon");
            if (selectedIcon == null) selectedIcon = "";
        }
        // 重建时以保存的选中图标为准，不再从 Intent 读旧值。
        if (savedInstanceState != null && savedInstanceState.containsKey("selectedIcon")) {
            selectedIcon = savedInstanceState.getString("selectedIcon", "");
            if (selectedIcon == null) selectedIcon = "";
        }

        // 图标选择器（1.0.130 起网格对话框）：编辑时按当前图标选中，新建时默认“自动”。
        iconPreview = findViewById(R.id.icon_preview);
        iconLabel = findViewById(R.id.tv_icon_label);
        android.view.View pickRow = findViewById(R.id.icon_pick_row);
        if (pickRow != null) pickRow.setOnClickListener(v -> openIconPicker());
        refreshIconPreview();
        // 名称改了，预览块跟着变（首字母的字/底色）；只重建一个 48dp 预览块。
        etName.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int st, int c, int a) {}
            @Override public void onTextChanged(CharSequence s, int st, int b, int c) {}
            @Override public void afterTextChanged(android.text.Editable s) {
                refreshIconPreview();
            }
        });

        btnSave = findViewById(R.id.btn_save);
        btnSave.setOnClickListener(v -> save());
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
            // 1.0.130：任务图标（""=自动，"none"=无图标）；存量未知图标回退到“自动”，
            // 不然编辑保存会被 Go 拒绝（同 AddServiceActivity 的 J-P2-15  guard）。
            if (selectedIcon != null && !selectedIcon.isEmpty() && !isKnownIcon(selectedIcon)) {
                toast("原图标已不在当前版本里，已按“自动”保存");
                selectedIcon = "";
            }
            t.put("icon", selectedIcon);
            final String fid = id;
            // J9-P2-6：校验都过了才上锁——校验失败直接 return 时不能锁，
            // 否则按钮永远点不了。锁在每次完成路径里由 resetSave() 解开。
            if (saving) return;
            saving = true;
            if (btnSave != null) btnSave.setEnabled(false);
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
                                    UiHelper.runOnUiSafe(this, () -> {
                                        resetSave();
                                        toast("标识「" + fid + "」已存在，换个标识再添加");
                                    });
                                    return;
                                }
                            }
                        }
                    }
                    String msg = c.cmdData("task.add", t);
                    UiHelper.runOnUiSafe(this, () -> {
                        resetSave();
                        toast(editMode ? "已保存" : (msg.isEmpty() ? "已添加任务「" + fid + "」" : msg));
                        finish();
                    });
                } catch (Exception e) {
                    UiHelper.runOnUiSafe(this, () -> {
                        resetSave();
                        toast((editMode ? "保存失败：" : "添加失败：") + e.getMessage());
                    });
                }
            }).start();
        } catch (Exception e) {
            toast("参数错误：" + e.getMessage());
        }
    }

    /** J9-P2-6：保存流程结束（成功/重名/失败）时解开保存锁、恢复按钮（同 AddServiceActivity.resetSave）。 */
    private void resetSave() {
        saving = false;
        if (btnSave != null) btnSave.setEnabled(true);
    }

    /** 图标选择器（1.0.130 起网格对话框，IconPicker）：点选后记下选中值、刷新预览。 */
    private void openIconPicker() {
        IconPicker.show(this, selectedIcon, etName.getText().toString().trim(), icon -> {
            selectedIcon = icon;
            refreshIconPreview();
        });
    }

    /** 刷新当前图标预览块（48dp，方向 A）+ 文字说明："" 时按名字推断首字母显示。 */
    private void refreshIconPreview() {
        if (iconPreview == null) return;
        iconPreview.removeAllViews();
        String name = etName.getText().toString().trim();
        // ""=自动时显示首字母块；已选值原样显示。
        String disp = (selectedIcon == null || selectedIcon.isEmpty()) ? "letter" : selectedIcon;
        if (!"none".equals(disp) && !"letter".equals(disp) && SvcIcon.drawable(disp) == 0) {
            disp = "letter";
        }
        iconPreview.addView(SvcIcon.tileView(this, disp, name, 48, true));
        if (iconLabel != null) iconLabel.setText(iconLabelText(disp));
    }

    /** 预览块旁边的文字。 */
    private String iconLabelText(String dispIcon) {
        if ("".equals(selectedIcon)) return "自动（首字母）";
        if ("letter".equals(selectedIcon)) return "首字母";
        if ("none".equals(selectedIcon)) return "无";
        return selectedIcon;
    }

    private static boolean isKnownIcon(String icon) {
        for (String n : SvcIcon.NAMES) if (n.equals(icon)) return true;
        return false;
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
