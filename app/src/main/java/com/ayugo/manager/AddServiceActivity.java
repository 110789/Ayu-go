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

    private EditText etName, etId, etExe, etArgs, etDir, etLogDir, etStartCmd, etStopCmd, etPanelUrl;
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
    // 图标选择器（1.0.74 起）：""=自动，"none"=无图标，其余是内置图标名或 "letter"。
    private String selectedIcon = "";
    private android.widget.LinearLayout iconPickerRow;
    private TextView letterBtnText; // 首字母按钮里的字，跟着名称变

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

        // 图标选择器（1.0.74 起）：编辑时按当前图标选中，新建时默认“自动”。
        iconPickerRow = findViewById(R.id.icon_picker_row);
        buildIconPicker();
        // 名称改了，首字母按钮里的字跟着变。
        etName.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int st, int c, int a) {}
            @Override public void onTextChanged(CharSequence s, int st, int b, int c) {}
            @Override public void afterTextChanged(android.text.Editable s) {
                if (letterBtnText != null) {
                    String n = s.toString().trim();
                    letterBtnText.setText(n.isEmpty() ? "A"
                            : SvcIcon.firstUpper(n));
                }
                // J5-P2-11：打字只刷首字母按钮一个（字已在上面改，底色按名字
                // 哈希算，见 refreshLetterButton），不再每敲一字重建 39 个
                // 按钮的 GradientDrawable；其余按钮只和选中态有关，选中没变不用动。
                refreshLetterButton();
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
            // 永远不消失。空就存 ""；无 scheme（大小写不敏感）就补 http://；
            // 有 scheme 就原样存。端口兜底只留给展示侧 resolvePanelUrl。
            String panelUrl = etPanelUrl.getText().toString().trim();
            if (!panelUrl.isEmpty()) {
                String lower = panelUrl.toLowerCase(java.util.Locale.ROOT);
                if (!lower.startsWith("http://") && !lower.startsWith("https://")) {
                    panelUrl = "http://" + panelUrl;
                }
            }
            svc.put("url", panelUrl);
            // 网页探测的 port 与 match 表单里没有，编辑时原样带回，不然会被清空
            if (editMode) {
                svc.put("port", port);
                svc.put("match", match);
            }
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
                                                // A8-P1-3：restart 走 60 秒专用超时。
                                                c2.cmdTimeout("restart", DaemonClient.RESTART_TIMEOUT_SEC, fid);
                                            } catch (Exception e) {
                                                // 页面已 finish，runOnUiSafe 会直接丢掉回调：
                                                // 失败提示改走 application context + 主线程
                                                // Handler，保证一定能显示出来。
                                                final String failMsg = "重启失败：" + e.getMessage();
                                                new android.os.Handler(android.os.Looper.getMainLooper()).post(() ->
                                                        android.widget.Toast.makeText(getApplicationContext(), failMsg,
                                                                android.widget.Toast.LENGTH_SHORT).show());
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

    /** 图标选择器（1.0.74 起）：按 SvcIcon.NAMES 的顺序横排一排 48dp 的按钮；
     *  内置图标是 tint 上色的 vector，首字母按钮里的字跟着名称变，自动/无图标是文字按钮。 */
    private void buildIconPicker() {
        if (iconPickerRow == null) return;
        iconPickerRow.removeAllViews();
        for (int i = 0; i < SvcIcon.NAMES.length; i++) {
            final String icon = SvcIcon.NAMES[i];
            android.widget.FrameLayout btn = new android.widget.FrameLayout(this);
            android.widget.LinearLayout.LayoutParams lp =
                    new android.widget.LinearLayout.LayoutParams(dp(48), dp(48));
            lp.setMargins(0, 0, dp(8), 0);
            btn.setLayoutParams(lp);
            btn.setTag(icon);
            if ("letter".equals(icon)) {
                TextView tv = new TextView(this);
                String n = etName.getText().toString().trim();
                tv.setText(n.isEmpty() ? "A" : SvcIcon.firstUpper(n));
                tv.setTextSize(20);
                tv.setTypeface(null, android.graphics.Typeface.BOLD);
                tv.setTextColor(0xffffffff);
                tv.setGravity(android.view.Gravity.CENTER);
                android.widget.FrameLayout.LayoutParams tp =
                        new android.widget.FrameLayout.LayoutParams(
                                android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                                android.widget.FrameLayout.LayoutParams.MATCH_PARENT);
                tv.setLayoutParams(tp);
                btn.addView(tv);
                letterBtnText = tv;
            } else if ("".equals(icon) || "none".equals(icon)) {
                TextView tv = new TextView(this);
                tv.setText("".equals(icon) ? "自动" : "无");
                tv.setTextSize(13);
                tv.setTypeface(null, android.graphics.Typeface.BOLD);
                tv.setTextColor(getColor(R.color.text_secondary));
                tv.setGravity(android.view.Gravity.CENTER);
                android.widget.FrameLayout.LayoutParams tp =
                        new android.widget.FrameLayout.LayoutParams(
                                android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                                android.widget.FrameLayout.LayoutParams.MATCH_PARENT);
                tv.setLayoutParams(tp);
                btn.addView(tv);
            } else {
                android.widget.ImageView iv = new android.widget.ImageView(this);
                iv.setImageResource(SvcIcon.drawable(icon));
                iv.setColorFilter(getColor(SvcIcon.tintRes(icon)),
                        android.graphics.PorterDuff.Mode.SRC_IN);
                int pad = dp(10);
                iv.setPadding(pad, pad, pad, pad);
                android.widget.FrameLayout.LayoutParams ip =
                        new android.widget.FrameLayout.LayoutParams(
                                android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                                android.widget.FrameLayout.LayoutParams.MATCH_PARENT);
                iv.setLayoutParams(ip);
                btn.addView(iv);
            }
            btn.setOnClickListener(v -> {
                selectedIcon = icon;
                refreshIconPicker();
            });
            iconPickerRow.addView(btn);
        }
        refreshIconPicker();
    }

    /** 给选择器每个按钮上底色 + 描边：选中的是 2dp 蓝描边，没选中的是 1dp 灰描边。
     *  首字母按钮的底色按当前名称算（和列表里 letter 的颜色算法一致）。 */
    private void refreshIconPicker() {
        if (iconPickerRow == null) return;
        for (int i = 0; i < iconPickerRow.getChildCount(); i++) {
            android.view.View child = iconPickerRow.getChildAt(i);
            String icon = (String) child.getTag();
            boolean sel = icon.equals(selectedIcon);
            android.graphics.drawable.GradientDrawable bg =
                    new android.graphics.drawable.GradientDrawable();
            bg.setCornerRadius(dp(14));
            if ("letter".equals(icon)) {
                Models.Svc tmp = new Models.Svc();
                tmp.name = etName.getText().toString().trim();
                bg.setColor(SvcIcon.letterColor(this, tmp));
            } else if ("".equals(icon) || "none".equals(icon)) {
                bg.setColor(0x00000000);
            } else {
                bg.setColor(getColor(SvcIcon.bgRes(icon)));
            }
            bg.setStroke(sel ? dp(2) : dp(1),
                    getColor(sel ? R.color.brand_blue : R.color.pill_border));
            child.setBackground(bg);
        }
    }

    /** J5-P2-11：打字时只刷首字母按钮一个（字 + 按名字哈希算的底色），
     * 其余 38 个按钮的底色/描边只和选中态有关，不用跟着重建。
     * refreshIconPicker() 只留给选中变化（点选）和初建。 */
    private void refreshLetterButton() {
        if (iconPickerRow == null) return;
        for (int i = 0; i < iconPickerRow.getChildCount(); i++) {
            android.view.View child = iconPickerRow.getChildAt(i);
            if (!"letter".equals(child.getTag())) continue;
            boolean sel = "letter".equals(selectedIcon);
            android.graphics.drawable.GradientDrawable bg =
                    new android.graphics.drawable.GradientDrawable();
            bg.setCornerRadius(dp(14));
            Models.Svc tmp = new Models.Svc();
            tmp.name = etName.getText().toString().trim();
            bg.setColor(SvcIcon.letterColor(this, tmp));
            bg.setStroke(sel ? dp(2) : dp(1),
                    getColor(sel ? R.color.brand_blue : R.color.pill_border));
            child.setBackground(bg);
            return;
        }
    }

    private static boolean isKnownIcon(String icon) {
        for (String n : SvcIcon.NAMES) if (n.equals(icon)) return true;
        return false;
    }

    private int dp(float v) {
        return Math.round(v * getResources().getDisplayMetrics().density);
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
