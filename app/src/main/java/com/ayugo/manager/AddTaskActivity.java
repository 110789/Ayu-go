package com.ayugo.manager;

import android.app.Activity;
import android.os.Bundle;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

/**
 * 添加/编辑定时任务（1.0.182）：触发方式八选一，选完只显示对应字段；
 * 执行条件（充电/WiFi/解锁 + 不满足时补跑或跳过）；命令/目录/超时/
 * 失败通知；启用与息屏唤醒。旧触发格式 daily/week/month/every/boot
 * 回填解析后原样拼回，不丢。
 */
public class AddTaskActivity extends Activity {

    private EditText etName, etId, etCmd, etDir, etTimeout;
    private android.widget.Spinner spTriggerKind, spCondMiss;
    private EditText etTrigTime, etTrigWeekdays, etTrigMonthDay, etTrigInterval, etTrigBootDelay, etTrigWifi;
    private TextView tvTriggerNote;
    private CheckBox cbCondCharging, cbCondUnlock, cbNotifyFail, cbWake;
    private EditText etCondWifi;
    private CheckBox cbEnabled;
    private static final String[] TRIGGER_NAMES = {"每天", "每周", "每月", "间隔", "开机后", "插电时", "连WiFi时", "解锁时"};
    private static final String[] TRIGGER_NOTES = {
            "每天到点执行", "每周选定的星期到点执行", "每月选定的日期到点执行",
            "每隔一段时间执行", "开机后延迟一段时间执行一次",
            "插上电时执行一次，拔电再插才再执行", "连上这个 WiFi 时执行一次，断开重连才再执行",
            "解锁时执行一次"};
    private Button btnSave;
    private boolean saving = false; // J9-P2-6：连点“保存任务”会发两次 task.add（同 AddServiceActivity 的 guard）
    private boolean editMode;
    // 编辑时认不出的旧触发串原样保留：用户没改触发字段就保存时不覆盖它。
    private String unknownTrigger = "";
    // 图标选择器（1.0.130 起，与服务共用 IconPicker 网格对话框）：""=自动，"none"=无图标，其余是内置图标名或 "letter"。
    private String selectedIcon = "";
    private android.widget.FrameLayout iconPreview; // 当前图标预览块（48dp，方向 A）
    private TextView iconLabel; // 当前图标的文字说明（自动/首字母/无/图标名）
    private String iconPreviewKey = null;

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
        etCmd = findViewById(R.id.et_cmd);
        etDir = findViewById(R.id.et_dir);
        etTimeout = findViewById(R.id.et_timeout);
        cbEnabled = findViewById(R.id.cb_enabled);
        spTriggerKind = findViewById(R.id.sp_trigger_kind);
        spCondMiss = findViewById(R.id.sp_cond_miss);
        etTrigTime = findViewById(R.id.et_trig_time);
        etTrigWeekdays = findViewById(R.id.et_trig_weekdays);
        etTrigMonthDay = findViewById(R.id.et_trig_month_day);
        etTrigInterval = findViewById(R.id.et_trig_interval);
        etTrigBootDelay = findViewById(R.id.et_trig_boot_delay);
        etTrigWifi = findViewById(R.id.et_trig_wifi);
        tvTriggerNote = findViewById(R.id.tv_trigger_note);
        cbCondCharging = findViewById(R.id.cb_cond_charging);
        cbCondUnlock = findViewById(R.id.cb_cond_unlock);
        etCondWifi = findViewById(R.id.et_cond_wifi);
        cbNotifyFail = findViewById(R.id.cb_notify_fail);
        cbWake = findViewById(R.id.cb_wake);

        android.widget.ArrayAdapter<String> trigAdapter = new android.widget.ArrayAdapter<>(this,
                R.layout.spinner_item, TRIGGER_NAMES);
        trigAdapter.setDropDownViewResource(R.layout.spinner_dropdown_item);
        spTriggerKind.setAdapter(trigAdapter);
        UiHelper.styleSpinner(spTriggerKind);
        spTriggerKind.setOnItemSelectedListener(new android.widget.AdapterView.OnItemSelectedListener() {
            @Override public void onItemSelected(android.widget.AdapterView<?> parent, android.view.View v, int pos, long id) {
                showTriggerFields(pos);
            }
            @Override public void onNothingSelected(android.widget.AdapterView<?> parent) {}
        });
        android.widget.ArrayAdapter<String> missAdapter = new android.widget.ArrayAdapter<>(this,
                R.layout.spinner_item, new String[]{"等条件满足补跑", "跳过本次"});
        missAdapter.setDropDownViewResource(R.layout.spinner_dropdown_item);
        spCondMiss.setAdapter(missAdapter);
        UiHelper.styleSpinner(spCondMiss);

        // 编辑模式：回填现有内容，标识锁住不让改。
        editMode = getIntent().getBooleanExtra("edit", false);
        if (editMode) {
            TextView tvTitle = findViewById(R.id.tv_title);
            if (tvTitle != null) tvTitle.setText("编辑任务");
            etName.setText(getIntent().getStringExtra("name"));
            etId.setText(getIntent().getStringExtra("id"));
            etId.setEnabled(false);
            fillTrigger(getIntent().getStringExtra("trigger"));
            etCmd.setText(getIntent().getStringExtra("cmd"));
            etDir.setText(getIntent().getStringExtra("dir"));
            etTimeout.setText(String.valueOf(getIntent().getIntExtra("timeout", 1800)));
            cbEnabled.setChecked(getIntent().getBooleanExtra("enabled", false));
            selectedIcon = getIntent().getStringExtra("icon");
            if (selectedIcon == null) selectedIcon = "";
            cbCondCharging.setChecked(getIntent().getBooleanExtra("cond_charging", false));
            String cw = getIntent().getStringExtra("cond_wifi_ssid");
            etCondWifi.setText(cw == null ? "" : cw);
            cbCondUnlock.setChecked(getIntent().getBooleanExtra("cond_unlock", false));
            spCondMiss.setSelection("skip".equals(getIntent().getStringExtra("cond_miss")) ? 1 : 0);
            cbNotifyFail.setChecked(!getIntent().getBooleanExtra("notify_fail_off", false));
            cbWake.setChecked(!getIntent().getBooleanExtra("wake_off", false));
        } else {
            etTrigTime.setText("08:30");
            etTimeout.setText("1800");
            showTriggerFields(0);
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
        String trigger = buildTrigger();
        if (trigger == null) return;
        String cmd = etCmd.getText().toString().trim();
        if (name.isEmpty()) { toast("请填名称"); return; }
        if (id.isEmpty()) id = UiHelper.slugify(name);
        if (id.isEmpty()) id = "task-" + System.currentTimeMillis(); // 纯中文名生成不出标识时用时间戳兜底
        if (!UiHelper.validId(id)) { toast("标识只能用小写字母、数字、- 和 _，且以字母或数字开头"); return; }
        if (cmd.isEmpty()) { toast("请填命令"); return; }
        String timeoutText = etTimeout.getText().toString().trim();
        int timeoutSec;
        if (timeoutText.isEmpty()) {
            timeoutSec = 1800;
        } else {
            try {
                timeoutSec = Integer.parseInt(timeoutText);
            } catch (Exception e) {
                toast("超时请填数字，单位秒");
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
            if (selectedIcon != null && !selectedIcon.isEmpty() && !SvcIcon.isKnown(selectedIcon)) {
                toast("原图标已不在当前版本里，已按“自动”保存");
                selectedIcon = "";
            }
            t.put("icon", selectedIcon);
            t.put("cond_charging", cbCondCharging.isChecked());
            t.put("cond_wifi_ssid", etCondWifi.getText().toString().trim());
            t.put("cond_unlock", cbCondUnlock.isChecked());
            t.put("cond_miss", spCondMiss.getSelectedItemPosition() == 1 ? "skip" : "wait");
            t.put("notify_fail_off", !cbNotifyFail.isChecked());
            t.put("wake_off", !cbWake.isChecked());
            final String fid = id;
            final android.content.Context appCtx = getApplicationContext();
            // J9-P2-6：校验都过了才上锁——校验失败直接 return 时不能锁，
            // 否则按钮永远点不了。锁在每次完成路径里由 resetSave() 解开。
            if (saving) return;
            saving = true;
            if (btnSave != null) btnSave.setEnabled(false);
            new Thread(() -> {
                try {
                    DaemonClient c = UiHelper.clientFromPrefs(appCtx);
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


    /** 按触发方式只显示对应字段，注释只在触发方式这一块保留。 */
    private void showTriggerFields(int pos) {
        // 每天/每周/每月共用执行时间；每周多星期、每月多日期。
        findViewById(R.id.row_trig_time).setVisibility(pos <= 2 ? android.view.View.VISIBLE : android.view.View.GONE);
        findViewById(R.id.row_trig_weekdays).setVisibility(pos == 1 ? android.view.View.VISIBLE : android.view.View.GONE);
        findViewById(R.id.row_trig_month_day).setVisibility(pos == 2 ? android.view.View.VISIBLE : android.view.View.GONE);
        findViewById(R.id.row_trig_interval).setVisibility(pos == 3 ? android.view.View.VISIBLE : android.view.View.GONE);
        findViewById(R.id.row_trig_boot_delay).setVisibility(pos == 4 ? android.view.View.VISIBLE : android.view.View.GONE);
        findViewById(R.id.row_trig_wifi).setVisibility(pos == 6 ? android.view.View.VISIBLE : android.view.View.GONE);
        tvTriggerNote.setText(TRIGGER_NOTES[pos]);
    }

    /** H:MM / HH:MM 都认（与 Go spec.parseClock 一致），拼串时归一成 HH:MM。 */
    private String normClock(String s) {
        String[] p = s.split(":", -1);
        if (p.length != 2) return null;
        // 只认纯数字段：parseInt 会放行 "+8:+5"，拼出的触发串守护进程不认。
        if (!isDigits(p[0], 1, 2) || !isDigits(p[1], 2, 2)) return null;
        int h = Integer.parseInt(p[0]);
        int m = Integer.parseInt(p[1]);
        if (h > 23 || m > 59) return null;
        return String.format(java.util.Locale.US, "%02d:%02d", h, m);
    }

    private static boolean isDigits(String s, int minLen, int maxLen) {
        if (s.length() < minLen || s.length() > maxLen) return false;
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c < '0' || c > '9') return false;
        }
        return true;
    }

    /** 间隔格式与 Go spec.ParseDuration 一致：数字+ s/m/h/d，总长 1m–30d。 */
    private boolean validDuration(String s) {
        if (s.length() < 2) return false;
        char unit = s.charAt(s.length() - 1);
        long mult;
        switch (unit) {
            case 's': mult = 1; break;
            case 'm': mult = 60; break;
            case 'h': mult = 3600; break;
            case 'd': mult = 86400; break;
            default: return false;
        }
        try {
            long n = Long.parseLong(s.substring(0, s.length() - 1));
            if (n <= 0) return false;
            // 先按上限卡 n 再乘：极大数字直接乘会 long 溢出绕过范围检查。
            if (n > (30L * 86400) / mult) return false;
            long sec = n * mult;
            return sec >= 60;
        } catch (Exception e) { return false; }
    }

    /** 表单拼触发串；校验不过 toast 并返回 null。 */
    private String buildTrigger() {
        int pos = spTriggerKind.getSelectedItemPosition();
        String time = etTrigTime.getText().toString().trim();
        // 旧触发串认不出且用户没填新时间：原样带回，不覆盖。
        if (!unknownTrigger.isEmpty() && pos == 0 && time.isEmpty()) return unknownTrigger;
        String clock = normClock(time);
        switch (pos) {
            case 0:
                if (clock == null) { toast("执行时间要写成 HH:MM"); return null; }
                return "daily@" + clock;
            case 1: {
                String days = etTrigWeekdays.getText().toString().trim().replace(" ", "");
                if (clock == null) { toast("执行时间要写成 HH:MM"); return null; }
                if (days.isEmpty()) { toast("请填星期，如 1,3,5"); return null; }
                for (String p : days.split(",", -1)) {
                    try {
                        int n = Integer.parseInt(p);
                        if (n < 1 || n > 7) throw new NumberFormatException();
                    } catch (Exception e) { toast("星期只能是 1-7，如 1,3,5"); return null; }
                }
                return "week@" + days + "@" + clock;
            }
            case 2: {
                String day = etTrigMonthDay.getText().toString().trim();
                if (clock == null) { toast("执行时间要写成 HH:MM"); return null; }
                int dayNum;
                try {
                    dayNum = Integer.parseInt(day);
                    if (dayNum < 1 || dayNum > 31) throw new NumberFormatException();
                } catch (Exception e) { toast("每月几号只能是 1-31"); return null; }
                return "month@" + dayNum + "@" + clock;
            }
            case 3: {
                String v = etTrigInterval.getText().toString().trim();
                if (v.isEmpty()) { toast("请填间隔，如 6h"); return null; }
                if (!validDuration(v)) { toast("间隔要写成 30m、6h、1d 这样，且在 1m–30d 之间"); return null; }
                return "every@" + v;
            }
            case 4: {
                String v = etTrigBootDelay.getText().toString().trim();
                if (v.isEmpty()) { toast("请填开机后延迟，如 2m"); return null; }
                if (!validDuration(v)) { toast("开机后延迟要写成 2m、1h 这样，且在 1m–30d 之间"); return null; }
                return "boot@" + v;
            }
            case 5:
                return "charging@";
            case 6: {
                String v = etTrigWifi.getText().toString().trim();
                if (v.isEmpty()) { toast("请填 WiFi 名称"); return null; }
                return "wifi@" + v;
            }
            default:
                return "unlock@";
        }
    }

    /** 编辑回填：把触发串解析回表单字段。 */
    private void fillTrigger(String trigger) {
        if (trigger == null) trigger = "";
        int pos = 0;
        boolean recognized = false;
        try {
            if (trigger.startsWith("daily@")) {
                pos = 0; etTrigTime.setText(trigger.substring(6)); recognized = true;
            } else if (trigger.startsWith("week@")) {
                pos = 1;
                String[] parts = trigger.substring(5).split("@");
                if (parts.length == 2) { etTrigWeekdays.setText(parts[0]); etTrigTime.setText(parts[1]);  recognized = true; }
            } else if (trigger.startsWith("month@")) {
                pos = 2;
                String[] parts = trigger.substring(6).split("@");
                if (parts.length == 2) { etTrigMonthDay.setText(parts[0]); etTrigTime.setText(parts[1]);  recognized = true; }
            } else if (trigger.startsWith("every@")) {
                pos = 3; etTrigInterval.setText(trigger.substring(6)); recognized = true;
            } else if (trigger.startsWith("boot@")) {
                pos = 4; etTrigBootDelay.setText(trigger.substring(5)); recognized = true;
            } else if (trigger.startsWith("charging@")) {
                pos = 5; recognized = true;
            } else if (trigger.startsWith("wifi@")) {
                pos = 6; etTrigWifi.setText(trigger.substring(5)); recognized = true;
            } else if (trigger.startsWith("unlock@")) {
                pos = 7; recognized = true;
            }
        } catch (Exception e) {
            android.util.Log.w("Ayu-go", "触发串回填失败，原样保留：" + trigger, e);
        }
        if (!recognized && !trigger.isEmpty()) {
            unknownTrigger = trigger;
            toast("原触发方式认不出，不改触发字段保存会原样保留");
        }
        spTriggerKind.setSelection(pos);
        showTriggerFields(pos);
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
        String name = etName.getText().toString().trim();
        String key = selectedIcon + "\u0000" + name;
        if (key.equals(iconPreviewKey)) return;
        iconPreviewKey = key;
        iconPreview.removeAllViews();
        // ""=自动时显示首字母块；已选值原样显示。
        String disp = (selectedIcon == null || selectedIcon.isEmpty()) ? "letter" : selectedIcon;
        if (!"none".equals(disp) && !"letter".equals(disp) && SvcIcon.drawable(disp) == 0) {
            disp = "letter";
        }
        iconPreview.addView(SvcIcon.tileView(this, disp, name, 48, true));
        if (iconLabel != null) iconLabel.setText(iconLabelText());
    }

    /** 预览块旁边的文字。 */
    private String iconLabelText() {
        if ("".equals(selectedIcon)) return "自动，首字母";
        if ("letter".equals(selectedIcon)) return "首字母";
        if ("none".equals(selectedIcon)) return "无";
        return selectedIcon;
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
