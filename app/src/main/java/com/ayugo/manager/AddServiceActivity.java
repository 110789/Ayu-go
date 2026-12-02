package com.ayugo.manager;

import android.app.Activity;
import android.app.AlertDialog;
import android.os.Bundle;
import android.widget.ArrayAdapter;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.Spinner;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

/** 添加服务：名称/标识/程序路径/参数/目录/类型/自启/守护/日志 → svc.add。 */
public class AddServiceActivity extends Activity {

    private EditText etName, etId, etExe, etArgs, etDir, etLogDir, etStartCmd, etStopCmd, etPanelUrl, etMatch;
    private Spinner spKind;
    private CheckBox cbAuto, cbRestart, cbLog;
    private Button btnSave;
    private boolean saving = false; // A8-P2-9：连点“保存服务”会发两次 svc.add
    private boolean editMode;
    private boolean wasRunning;
    // 编辑时原样带回的字段（表单里没有，svc.add 是同名覆盖，不发就被清空）
    private int port;
    private String url = "";
    private String match = "";
    // 图标选择器（1.0.74 起横滑一排，1.0.130 起网格对话框）：""=自动，"none"=无图标，其余是内置图标名或 "letter"。
    private String selectedIcon = "";
    private android.widget.FrameLayout iconPreview; // 当前图标预览块（48dp，方向 A）
    private TextView iconLabel; // 当前图标的文字说明（自动/首字母/无/图标名）

    @Override
    protected void onSaveInstanceState(Bundle outState) {
        super.onSaveInstanceState(outState);
        outState.putString("selectedIcon", selectedIcon); // J-P2-16：重建后别被 Intent 旧值盖掉
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        UiHelper.applyTheme(this);
        setContentView(R.layout.activity_add_service);
        UiHelper.setupEdgeToEdge(this);
        UiHelper.applyInsets(findViewById(R.id.root_layout));


        etName = findViewById(R.id.et_name);
        etId = findViewById(R.id.et_id);
        etExe = findViewById(R.id.et_exe);
        etArgs = findViewById(R.id.et_args);
        etStartCmd = findViewById(R.id.et_start_cmd);
        etStopCmd = findViewById(R.id.et_stop_cmd);
        etMatch = findViewById(R.id.et_match); // H4：匹配特征表单化
        etPanelUrl = findViewById(R.id.et_panel_url);
        etDir = findViewById(R.id.et_dir);
        etLogDir = findViewById(R.id.et_log_dir); // 1.0.118：日志目录（可空）
        spKind = findViewById(R.id.sp_kind);
        cbAuto = findViewById(R.id.cb_auto);
        cbRestart = findViewById(R.id.cb_restart);
        cbLog = findViewById(R.id.cb_log);

        // 第三项“应用”：守护进程里 kind=app，经 shell 启动（配 Match 认活进程）。
        ArrayAdapter<String> adapter = new ArrayAdapter<>(this,
                android.R.layout.simple_spinner_item, new String[]{"程序", "脚本（.sh/.py/.js 按扩展名自动识别）", "应用（经 shell 启动）"});
        adapter.setDropDownViewResource(android.R.layout.simple_spinner_dropdown_item);
        spKind.setAdapter(adapter);

        // 编辑模式：回填现有内容，标识是主键、改了等于新建一个服务，所以锁住不让改
        editMode = getIntent().getBooleanExtra("edit", false);
        wasRunning = getIntent().getBooleanExtra("running", false);
        if (editMode) {
            TextView tvTitle = findViewById(R.id.tv_title);
            if (tvTitle != null) tvTitle.setText("编辑服务");
            etName.setText(getIntent().getStringExtra("name"));
            etId.setText(getIntent().getStringExtra("id"));
            etId.setEnabled(false);
            etExe.setText(getIntent().getStringExtra("exe"));
            etArgs.setText(getIntent().getStringExtra("args"));
            etStartCmd.setText(getIntent().getStringExtra("start_cmd"));
            etStopCmd.setText(getIntent().getStringExtra("stop_cmd"));
            port = getIntent().getIntExtra("port", 0);
            url = getIntent().getStringExtra("url");
            if (url == null) url = "";
            etPanelUrl.setText(url); // 1.0.84：面板地址回填（存的是完整 URL）
            match = getIntent().getStringExtra("match");
            if (match == null) match = "";
            etMatch.setText(match); // H4：编辑时回填已有匹配特征
            etDir.setText(getIntent().getStringExtra("dir"));
            etLogDir.setText(getIntent().getStringExtra("log_dir")); // 1.0.118：日志目录回填
            String k = getIntent().getStringExtra("kind");
            spKind.setSelection("script".equals(k) ? 1 : ("app".equals(k) ? 2 : 0));
            cbAuto.setChecked(getIntent().getBooleanExtra("auto", false));
            cbRestart.setChecked(getIntent().getBooleanExtra("restart", false));
            cbLog.setChecked(getIntent().getBooleanExtra("log", false));
            selectedIcon = getIntent().getStringExtra("icon");
            if (selectedIcon == null) selectedIcon = "";
        }
        // J-P2-16：重建时以保存的选中图标为准，不再从 Intent 读旧值。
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
        // 名称改了，首字母按钮里的字跟着变。
        etName.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int st, int c, int a) {}
            @Override public void onTextChanged(CharSequence s, int st, int b, int c) {}
            @Override public void afterTextChanged(android.text.Editable s) {
                // 名称改了，预览块跟着变（首字母的字/底色、自动推断的结果都可能变）；
                // 只重建一个 48dp 预览块，不碰选择器对话框。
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
        String exe = etExe.getText().toString().trim();
        String startCmd = etStartCmd.getText().toString().trim();
        if (name.isEmpty()) { toast("请填名称"); return; }
        if (id.isEmpty()) id = UiHelper.slugify(name);
        if (id.isEmpty()) id = "svc-" + System.currentTimeMillis(); // 纯中文名生成不出标识时用时间戳兜底
        if (!UiHelper.validId(id)) { toast("标识只能用小写字母、数字、- 和 _，且以字母或数字开头"); return; }
        // 填了启动命令时程序路径可空（守护进程走 shell -c 跑启动命令，不用程序路径）；
        // 没填启动命令时程序路径仍必填。
        if (exe.isEmpty() && startCmd.isEmpty()) { toast("请填程序路径（填了启动命令时可空）"); return; }

        try {
            JSONObject svc = new JSONObject();
            svc.put("id", id);
            svc.put("name", name);
            int kindPos = spKind.getSelectedItemPosition();
            svc.put("kind", kindPos == 1 ? "script" : (kindPos == 2 ? "app" : "program"));
            svc.put("exe", exe);
            svc.put("args", UiHelper.splitArgs(etArgs.getText().toString()));
            svc.put("start_cmd", startCmd);
            svc.put("stop_cmd", etStopCmd.getText().toString().trim());
            // 面板地址（1.0.84 起，J5-P1-1 改）：保存时存栏位原值，不再调
            // resolvePanelUrl 做端口兜底——空地址 + port>0 时兜底会把刚清掉
            // 的地址推导回 http://127.0.0.1:port，清不掉、卡片上 UI 按钮
            // 永远不消失。空就存 ""；无 scheme 也不再补 http://（J9-P1-1：
            // 保存时补 http:// 会把显示侧的 https 默认冲掉，公网面板被明文
            // 拦截打不开）。方案判定只留给展示侧 resolvePanelUrl
            //（local/private→http，其余→https）。
            String panelUrl = etPanelUrl.getText().toString().trim();
            svc.put("url", panelUrl);
            // H4：匹配特征已表单化，保存时按栏位值发；新建且栏位为空时不发，
            // 与旧行为一致。编辑时哪怕栏位被清空也要发 ""，不然旧值清不掉。
            // port 仍无表单，编辑时原样带回，不然会被清空。
            if (editMode) {
                svc.put("port", port);
            }
            String matchText = etMatch.getText().toString().trim();
            if (editMode || !matchText.isEmpty()) svc.put("match", matchText);
            svc.put("dir", etDir.getText().toString().trim());
            // 1.0.118：日志目录（只填目录）；空就存 ""，守护进程收到空串会清空。
            svc.put("log_dir", etLogDir.getText().toString().trim());
            svc.put("auto", cbAuto.isChecked());
            svc.put("restart", cbRestart.isChecked());
            svc.put("log", cbLog.isChecked());
            // J-P2-15（疑似，跨版本场景）：存量图标不在当前 NAMES 里时，选中项为空、直接保存会被 Go 拒绝；
            // 回退到“自动”并提示，不让编辑永远保存不了。
            if (selectedIcon != null && !selectedIcon.isEmpty() && !isKnownIcon(selectedIcon)) {
                toast("原图标已不在当前版本里，已按“自动”保存");
                selectedIcon = "";
            }
            svc.put("icon", selectedIcon); // 1.0.74：图标名（""=自动，"none"=无图标）
            // A8-P2-9：校验都过了才上锁——校验失败直接 return 时不能锁，
            // 否则按钮永远点不了。锁在每次完成路径里由 resetSave() 解开。
            if (saving) return;
            saving = true;
            if (btnSave != null) btnSave.setEnabled(false);
            final String fid = id;
            new Thread(() -> {
                try {
                    DaemonClient c = UiHelper.clientFromPrefs(this);
                    // J-P1-6：新建时查重 id，Go 的 svc.add 是 UPSERT，撞了会静默覆盖已有服务。
                    if (!editMode) {
                        JSONObject rep = c.report();
                        org.json.JSONArray svcs = rep.optJSONArray("services");
                        if (svcs != null) {
                            for (int i = 0; i < svcs.length(); i++) {
                                org.json.JSONObject s = svcs.optJSONObject(i);
                                if (s != null && fid.equals(s.optString("id", ""))) {
                                    UiHelper.runOnUiSafe(this, () -> {
                                        resetSave();
                                        toast("标识「" + fid + "」已存在，换个标识再添加");
                                    });
                                    return;
                                }
                            }
                        }
                    }
                    String msg = c.cmdData("svc.add", svc);
                    UiHelper.runOnUiSafe(this, () -> {
                        resetSave();
                        if (editMode && wasRunning) {
                            // 正在跑的服务改了配置，老进程不会自己换新配置，问一句要不要立即重启
                            AlertDialog dlg = new AlertDialog.Builder(AddServiceActivity.this)
                                    .setMessage("已保存，重启服务后生效。现在重启吗？")
                                    .setPositiveButton("立即重启", (d, w) -> {
                                        // 1.0.120：点下去立刻给反馈并回主页——重启本身要几秒
                                        //（停：等进程退出；起：等就绪），以前是等它全跑完才
                                        // toast + finish，中间页面一动不动看着像卡死。
                                        // 重启在后台线程照常跑，成功不用再提示（人已在主页
                                        // 列表上，看得到服务的新状态）。
                                        // A8-P1-2：主页 onResume 靠 restart_pending 知道
                                        // 要补刷一次重启后的状态；用完即清。
                                        getSharedPreferences("ayu_native", MODE_PRIVATE).edit()
                                                .putBoolean("restart_pending", true).apply();
                                        // A8-P2-11：工作线程别攥着已 finish 的 Activity
                                        //（连同它的视图层级一起被留到重启返回，最长
                                        // 60 秒）；clientFromPrefs 只读 prefs/assets，
                                        // 用 application context 就够了。
                                        final android.content.Context appCtx = getApplicationContext();
                                        toast("正在重启…");
                                        finish();
                                        new Thread(() -> {
                                            try {
                                                DaemonClient c2 = UiHelper.clientFromPrefs(appCtx);
                                                // J9-P2-3：重启超时按该服务的 stopTimeoutSec 算：
                                                // max(60, stopTimeoutSec + 15)；读不到就用默认 60 秒。
                                                int timeoutSec = DaemonClient.RESTART_TIMEOUT_SEC;
                                                try {
                                                    JSONObject rep = c2.report();
                                                    org.json.JSONArray svcs = rep.optJSONArray("services");
                                                    if (svcs != null) {
                                                        for (int i = 0; i < svcs.length(); i++) {
                                                            JSONObject s = svcs.optJSONObject(i);
                                                            if (s != null && fid.equals(s.optString("id", ""))) {
                                                                timeoutSec = Math.max(60,
                                                                        s.optInt("stop_timeout_sec", 0) + 15);
                                                                break;
                                                            }
                                                        }
                                                    }
                                                } catch (Exception ignored) {}
                                                c2.cmdTimeout("restart", timeoutSec, fid);
                                            } catch (Exception e) {
                                                // 页面已 finish，runOnUiSafe 会直接丢掉回调：
                                                // 失败提示改走 application context + 主线程
                                                // Handler，保证一定能显示出来。
                                                final String failMsg = "重启失败：" + e.getMessage();
                                                new android.os.Handler(android.os.Looper.getMainLooper()).post(() ->
                                                        android.widget.Toast.makeText(getApplicationContext(), failMsg,
                                                                android.widget.Toast.LENGTH_SHORT).show());
                                            } finally {
                                                // J9-P2-2：重启完成信号（成功或失败都置位）——
                                                // 主页 onResume 收到就刷新到最终态，慢于 8 秒的
                                                // 重启不再只靠延时刷新。
                                                MainActivity.restartCompletedAt = System.currentTimeMillis();
                                            }
                                        }).start();
                                    })
                                    .setNegativeButton("稍后", (d, w) -> finish())
                                    .setOnCancelListener(d -> finish())
                                    .create();
                            UiHelper.blurBehind(AddServiceActivity.this, dlg);
                            // 1.0.61：弹窗本身也用玻璃底
                            if (dlg.getWindow() != null) dlg.getWindow().setBackgroundDrawableResource(R.drawable.bg_glass_dialog);
                            dlg.show();
                        } else {
                            toast(editMode ? "已保存" : (msg.isEmpty() ? "已添加服务「" + fid + "」" : msg));
                            finish();
                        }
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

    /** A8-P2-9：保存流程结束（成功/重名/失败）时解开保存锁、恢复按钮。 */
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

    /** 刷新当前图标预览块（48dp，方向 A）+ 文字说明："" 时按名字推断显示实际图标。 */
    private void refreshIconPreview() {
        if (iconPreview == null) return;
        iconPreview.removeAllViews();
        String name = etName.getText().toString().trim();
        Models.Svc tmp = new Models.Svc();
        tmp.name = name;
        tmp.id = etId.getText().toString().trim();
        tmp.icon = selectedIcon;
        String disp = SvcIcon.resolve(tmp);
        if (!"none".equals(disp) && !"letter".equals(disp) && SvcIcon.drawable(disp) == 0) {
            disp = "letter";
        }
        iconPreview.addView(SvcIcon.tileView(this, disp, name, 48, true));
        if (iconLabel != null) iconLabel.setText(iconLabelText(disp));
    }

    /** 预览块旁边的文字：自动要写清推断出的实际图标，免得用户猜。 */
    private String iconLabelText(String dispIcon) {
        if ("".equals(selectedIcon)) {
            return "letter".equals(dispIcon) ? "自动（首字母）" : "自动（" + dispIcon + "）";
        }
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
