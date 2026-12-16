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

/**
 * 添加/编辑服务（1.0.182 起三种类型分开表单）：
 * 程序/脚本/应用各看各的字段，共用探活/依赖/条件/开关组件。
 * 编辑时锁定类型，免得中途改类型丢字段；表单里不显示的旧字段
 * （如脚本服务原有的匹配特征）原样带回保存，不丢。
 */
public class AddServiceActivity extends Activity {

    private EditText etName, etId, etExe, etArgs, etDir, etLogDir, etStartCmd, etStopCmd, etPanelUrl, etMatch;
    private EditText etScriptPath, etScriptArgs, etScriptDir, etScriptLogDir, etScriptStartCmd, etScriptStopCmd;
    private EditText etAppStartCmd, etAppStopCmd, etAppLogDir;
    private TextView tvAppLabel;
    // 应用选择全屏覆盖页（1.0.184）：整页切换，不用对话框。
    private android.view.View appPickerPage;
    private TextView tvAppPickerStatus;
    private android.widget.ListView lvAppPicker;
    private EditText etAppSearch;
    private final java.util.List<String[]> pickerApps = new java.util.ArrayList<>();
    private final java.util.List<String[]> pickerShown = new java.util.ArrayList<>();
    private ArrayAdapter<String> pickerAdapter;
    // 应用图标缓存（1.0.187）：包名→图标，限量 200，超出淘汰最旧。
    private final java.util.LinkedHashMap<String, android.graphics.drawable.Drawable> pickerIconCache =
            new java.util.LinkedHashMap<String, android.graphics.drawable.Drawable>(64, 0.75f, true) {
                @Override protected boolean removeEldestEntry(java.util.Map.Entry<String, android.graphics.drawable.Drawable> e) {
                    return size() > 200;
                }
            };
    private final java.util.concurrent.ExecutorService pickerIconPool =
            java.util.concurrent.Executors.newFixedThreadPool(3);
    private CheckBox cbAppBackground;
    private Spinner spAppBgMode;
    private EditText etAppServiceClass;
    private android.view.View groupAppBgMode, groupAppServiceClass;
    private String appPackage = "";
    // 启动命令模板是按哪个包名/服务类名生成的：重选应用后先拿旧包名认
    // 旧命令是不是模板（是才按新包名重生成，手改过的不覆盖）；服务类名
    // 改了同理，旧类名认模板、新类名同步进命令。
    private String templatePackage = "";
    private String templateServiceClass = "";
    private boolean appTemplateReady = false; // 初始回填期间不刷新模板，免得半成品状态误覆盖
    private boolean syncingServiceClass = false; // 代码回填类名时别触发类名监听重入
    private Spinner spKind, spHealthKind, spDepends;
    private EditText etHealthTarget, etHealthInterval, etHealthFailLimit;
    private CheckBox cbAfterUnlock, cbCondCharging;
    private EditText etCondWifi, etCondTimeStart, etCondTimeEnd;
    private java.util.List<String> dependIds = new java.util.ArrayList<>();
    private String pendingDependsOn = "";
    // 依赖下拉是否已从守护进程加载完：加载完后选“不依赖”就是真清除；
    // 没加载完/加载失败时才原样带回 pendingDependsOn，免得误清。
    private boolean dependsLoaded = false;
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
    private String iconPreviewKey = null; // 预览没变就不重建（名称每敲一字都触发）
    private android.window.OnBackInvokedCallback backCallback;
    // 图标加载中包名集合：快速滚动时同一包名只查一次 binder。
    private final java.util.Set<String> pickerIconInFlight =
            java.util.Collections.synchronizedSet(new java.util.HashSet<>());
    private static final Object PICKER_LOG_LOCK = new Object();

    @Override
    protected void onSaveInstanceState(Bundle outState) {
        super.onSaveInstanceState(outState);
        outState.putString("selectedIcon", selectedIcon); // J-P2-16：重建后别被 Intent 旧值盖掉
        // 深浅切换重建时应用选择别丢（Intent 里没有新建时选的包名）。
        outState.putString("appPackage", appPackage);
        outState.putString("templatePackage", templatePackage);
        outState.putString("templateServiceClass", templateServiceClass);
        outState.putString("match", match);
        if (tvAppLabel != null) outState.putString("appLabel", tvAppLabel.getText().toString());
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
        etMatch = findViewById(R.id.et_match);
        etPanelUrl = findViewById(R.id.et_panel_url);
        etDir = findViewById(R.id.et_dir);
        etLogDir = findViewById(R.id.et_log_dir);
        etScriptPath = findViewById(R.id.et_script_path);
        etScriptArgs = findViewById(R.id.et_script_args);
        etScriptDir = findViewById(R.id.et_script_dir);
        etScriptLogDir = findViewById(R.id.et_script_log_dir);
        etScriptStartCmd = findViewById(R.id.et_script_start_cmd);
        etScriptStopCmd = findViewById(R.id.et_script_stop_cmd);
        etAppStartCmd = findViewById(R.id.et_app_start_cmd);
        etAppStopCmd = findViewById(R.id.et_app_stop_cmd);
        etAppLogDir = findViewById(R.id.et_app_log_dir);
        tvAppLabel = findViewById(R.id.tv_app_label);
        cbAppBackground = findViewById(R.id.cb_app_background);
        spAppBgMode = findViewById(R.id.sp_app_bg_mode);
        etAppServiceClass = findViewById(R.id.et_app_service_class);
        groupAppBgMode = findViewById(R.id.group_app_bg_mode);
        groupAppServiceClass = findViewById(R.id.group_app_service_class);
        ArrayAdapter<String> bgModeAdapter = new ArrayAdapter<>(this,
                R.layout.spinner_item, new String[]{"打开后回桌面", "服务入口，不弹界面"});
        bgModeAdapter.setDropDownViewResource(R.layout.spinner_dropdown_item);
        spAppBgMode.setAdapter(bgModeAdapter);
        UiHelper.styleSpinner(spAppBgMode);
        spAppBgMode.setOnItemSelectedListener(new android.widget.AdapterView.OnItemSelectedListener() {
            @Override public void onItemSelected(android.widget.AdapterView<?> parent, android.view.View v, int pos, long id) {
                groupAppServiceClass.setVisibility(pos == 1 ? android.view.View.VISIBLE : android.view.View.GONE);
                refreshAppTemplateCmd();
            }
            @Override public void onNothingSelected(android.widget.AdapterView<?> parent) {}
        });
        spKind = findViewById(R.id.sp_kind);
        spHealthKind = findViewById(R.id.sp_health_kind);
        spDepends = findViewById(R.id.sp_depends);
        etHealthTarget = findViewById(R.id.et_health_target);
        etHealthInterval = findViewById(R.id.et_health_interval);
        etHealthFailLimit = findViewById(R.id.et_health_fail_limit);
        cbAfterUnlock = findViewById(R.id.cb_after_unlock);
        cbCondCharging = findViewById(R.id.cb_cond_charging);
        etCondWifi = findViewById(R.id.et_cond_wifi);
        etCondTimeStart = findViewById(R.id.et_cond_time_start);
        etCondTimeEnd = findViewById(R.id.et_cond_time_end);
        cbAuto = findViewById(R.id.cb_auto);
        cbRestart = findViewById(R.id.cb_restart);
        cbLog = findViewById(R.id.cb_log);

        // 三种类型分开表单：选哪种只显示哪种的字段卡。
        ArrayAdapter<String> adapter = new ArrayAdapter<>(this,
                R.layout.spinner_item, new String[]{"程序", "脚本，.sh/.py/.js", "应用，开机后台启动某个应用"});
        adapter.setDropDownViewResource(R.layout.spinner_dropdown_item);
        spKind.setAdapter(adapter);
        UiHelper.styleSpinner(spKind);
        spKind.setOnItemSelectedListener(new android.widget.AdapterView.OnItemSelectedListener() {
            @Override public void onItemSelected(android.widget.AdapterView<?> parent, android.view.View v, int pos, long id) {
                showKindGroup(pos);
            }
            @Override public void onNothingSelected(android.widget.AdapterView<?> parent) {}
        });
        ArrayAdapter<String> healthAdapter = new ArrayAdapter<>(this,
                R.layout.spinner_item, new String[]{"关闭", "端口探活", "网址探活"});
        healthAdapter.setDropDownViewResource(R.layout.spinner_dropdown_item);
        spHealthKind.setAdapter(healthAdapter);
        UiHelper.styleSpinner(spHealthKind);
        UiHelper.styleSpinner(spDepends);
        findViewById(R.id.app_pick_row).setOnClickListener(v -> openAppPicker());
        cbAppBackground.setOnCheckedChangeListener((v, checked) -> {
            groupAppBgMode.setVisibility(checked ? android.view.View.VISIBLE : android.view.View.GONE);
            refreshAppTemplateCmd();
        });
        groupAppBgMode.setVisibility(cbAppBackground.isChecked() ? android.view.View.VISIBLE : android.view.View.GONE);
        // 服务类名手改后同步进模板启动命令（命令是旧类名的模板才同步，
        // 手改过命令不覆盖）；代码回填类名时 syncingServiceClass 挡住重入。
        etAppServiceClass.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int st, int c, int a) {}
            @Override public void onTextChanged(CharSequence s, int st, int b, int c) {}
            @Override public void afterTextChanged(android.text.Editable s) {
                // 类名删空时先不刷新：不然探测会立刻把类名填回去，用户删不掉。
                if (!syncingServiceClass && !s.toString().trim().isEmpty()) refreshAppTemplateCmd();
            }
        });
        loadDependsOptions();

        // 编辑模式：回填现有内容，标识与类型锁住不让改（改标识等于
        // 新建，改类型会丢字段），按原类型进对应表单。
        editMode = getIntent().getBooleanExtra("edit", false);
        wasRunning = getIntent().getBooleanExtra("running", false);
        if (editMode) {
            TextView tvTitle = findViewById(R.id.tv_title);
            if (tvTitle != null) tvTitle.setText("编辑服务");
            etName.setText(getIntent().getStringExtra("name"));
            etId.setText(getIntent().getStringExtra("id"));
            etId.setEnabled(false);
            spKind.setEnabled(false);
            String exe = strExtra("exe"), args = strExtra("args");
            String startCmd = strExtra("start_cmd"), stopCmd = strExtra("stop_cmd");
            String dir = strExtra("dir"), logDir = strExtra("log_dir");
            // 三种表单各自回填同一批底层字段；不显示的字段保存时
            // 从成员变量原样带回（port/url/match 见 save）。
            etExe.setText(exe); etArgs.setText(args);
            etStartCmd.setText(startCmd); etStopCmd.setText(stopCmd);
            etDir.setText(dir); etLogDir.setText(logDir);
            etScriptPath.setText(exe); etScriptArgs.setText(args);
            etScriptStartCmd.setText(startCmd); etScriptStopCmd.setText(stopCmd);
            etScriptDir.setText(dir); etScriptLogDir.setText(logDir);
            etAppStartCmd.setText(startCmd); etAppStopCmd.setText(stopCmd);
            etAppLogDir.setText(logDir);
            port = getIntent().getIntExtra("port", 0);
            url = strExtra("url");
            etPanelUrl.setText(url);
            match = strExtra("match");
            etMatch.setText(match);
            String k = getIntent().getStringExtra("kind");
            int kindPos = "script".equals(k) ? 1 : ("app".equals(k) ? 2 : 0);
            spKind.setSelection(kindPos);
            showKindGroup(kindPos);
            cbAuto.setChecked(getIntent().getBooleanExtra("auto", false));
            cbRestart.setChecked(getIntent().getBooleanExtra("restart", false));
            cbLog.setChecked(getIntent().getBooleanExtra("log", false));
            selectedIcon = strExtra("icon");
            // 1.0.182 新功能回填。
            appPackage = strExtra("app_package");
            etAppServiceClass.setText(strExtra("app_service_class"));
            templatePackage = appPackage;
            templateServiceClass = etAppServiceClass.getText().toString().trim();
            cbAppBackground.setChecked(getIntent().getBooleanExtra("app_background", false));
            spAppBgMode.setSelection("service".equals(strExtra("app_bg_mode")) ? 1 : 0);
            groupAppBgMode.setVisibility(cbAppBackground.isChecked() ? android.view.View.VISIBLE : android.view.View.GONE);
            groupAppServiceClass.setVisibility(spAppBgMode.getSelectedItemPosition() == 1 ? android.view.View.VISIBLE : android.view.View.GONE);
            if (!appPackage.isEmpty()) tvAppLabel.setText(appPackage);
            String hk = strExtra("health_kind");
            spHealthKind.setSelection("port".equals(hk) ? 1 : ("url".equals(hk) ? 2 : 0));
            etHealthTarget.setText(strExtra("health_target"));
            int hi = getIntent().getIntExtra("health_interval_sec", 0);
            etHealthInterval.setText(hi > 0 ? String.valueOf(hi) : "60");
            int hf = getIntent().getIntExtra("health_fail_limit", 0);
            etHealthFailLimit.setText(hf > 0 ? String.valueOf(hf) : "3");
            cbAfterUnlock.setChecked(getIntent().getBooleanExtra("start_after_unlock", false));
            pendingDependsOn = strExtra("depends_on");
            cbCondCharging.setChecked(getIntent().getBooleanExtra("cond_charging", false));
            etCondWifi.setText(strExtra("cond_wifi_ssid"));
            etCondTimeStart.setText(strExtra("cond_time_start"));
            etCondTimeEnd.setText(strExtra("cond_time_end"));
        } else {
            etHealthInterval.setText("60");
            etHealthFailLimit.setText("3");
            showKindGroup(0);
        }
        // J-P2-16：重建时以保存的选中图标为准，不再从 Intent 读旧值。
        if (savedInstanceState != null && savedInstanceState.containsKey("selectedIcon")) {
            selectedIcon = savedInstanceState.getString("selectedIcon", "");
            if (selectedIcon == null) selectedIcon = "";
        }
        if (savedInstanceState != null && savedInstanceState.containsKey("appPackage")) {
            String pkg = savedInstanceState.getString("appPackage", "");
            if (pkg != null && !pkg.isEmpty()) {
                appPackage = pkg;
                String label = savedInstanceState.getString("appLabel", "");
                if (label != null && !label.isEmpty()) tvAppLabel.setText(label);
            }
            String m = savedInstanceState.getString("match", "");
            if (m != null && !m.isEmpty()) match = m;
            String tp = savedInstanceState.getString("templatePackage", "");
            if (tp != null && !tp.isEmpty()) templatePackage = tp;
            String tc = savedInstanceState.getString("templateServiceClass", null);
            if (tc != null) templateServiceClass = tc;
        }
        if (templatePackage.isEmpty()) templatePackage = appPackage;
        appTemplateReady = true;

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
        setupAppPickerPage();
        // 清单开了 enableOnBackInvokedCallback：Android 13+ 返回键走
        // 分发器、不再调 onBackPressed。只重写 onBackPressed 时，
        // 选择页开着按返回会直接退出表单。照 PanelActivity 注册回调，
        // 与 onBackPressed 共用 handleBack。
        if (android.os.Build.VERSION.SDK_INT >= android.os.Build.VERSION_CODES.TIRAMISU) {
            backCallback = this::handleBack;
            getOnBackInvokedDispatcher().registerOnBackInvokedCallback(0, backCallback);
        }
    }

    private void handleBack() {
        if (appPickerPage != null && appPickerPage.getVisibility() == android.view.View.VISIBLE) {
            closeAppPicker();
            return;
        }
        finish();
    }

    /** 应用选择覆盖页绑定：返回按钮与系统返回键都只回表单页。 */
    private void setupAppPickerPage() {
        appPickerPage = findViewById(R.id.app_picker_page);
        UiHelper.applyInsets(appPickerPage);
        tvAppPickerStatus = findViewById(R.id.tv_app_picker_status);
        lvAppPicker = findViewById(R.id.lv_app_picker);
        etAppSearch = findViewById(R.id.et_app_search);
        findViewById(R.id.btn_app_picker_back).setOnClickListener(v -> closeAppPicker());
        // 1.0.186 修列表渲染崩溃：原写法构造时不传数据、只 override
        // getCount/getView，super.getView() 内部调 getItem(pos) 访问
        // ArrayAdapter 空的内部列表抛 IndexOutOfBoundsException，
        // 列表一刷新 Activity 就崩掉返回上一层（真机 picker.log
        // 证实读取 177 个成功、死在列表刷新；1.0.182/183 对话框版
        // 同款写法同因）。现在 getItem/getItemId 明确指向
        // pickerShown，getView 自己 inflate 不走 super。
        pickerAdapter = new ArrayAdapter<String>(this, android.R.layout.simple_list_item_2, android.R.id.text1) {
            @Override public int getCount() { return pickerShown.size(); }
            @Override public String getItem(int pos) {
                return pos >= 0 && pos < pickerShown.size() ? pickerShown.get(pos)[0] : "";
            }
            @Override public long getItemId(int pos) { return pos; }
            @Override public android.view.View getView(int pos, android.view.View cv, android.view.ViewGroup parent) {
                if (pos < 0 || pos >= pickerShown.size()) {
                    return cv != null ? cv : new android.view.View(parent.getContext());
                }
                android.view.View v = cv;
                PickerHolder h;
                if (v == null || !(v.getTag() instanceof PickerHolder)) {
                    v = getLayoutInflater().inflate(R.layout.item_app_picker, parent, false);
                    h = new PickerHolder();
                    h.name = v.findViewById(R.id.tv_app_name);
                    h.pkg = v.findViewById(R.id.tv_app_pkg);
                    h.icon = v.findViewById(R.id.iv_app_icon);
                    v.setTag(h);
                } else {
                    h = (PickerHolder) v.getTag();
                }
                String[] a = pickerShown.get(pos);
                h.name.setText(a[0]);
                h.pkg.setText(a[1]);
                h.icon.setTag(a[1]);
                android.graphics.drawable.Drawable cached;
                synchronized (pickerIconCache) { cached = pickerIconCache.get(a[1]); }
                if (cached != null) {
                    h.icon.setImageDrawable(copyDrawable(cached));
                } else {
                    // 未命中先占位灰块，后台单查加载再回填；回填前核对
                    // 行当前包名，防 ListView 回收错位串图标。同一包名
                    // 加载中不重复提交（快速滚动原来每绑一次查一次）。
                    h.icon.setImageDrawable(null);
                    final String pkg = a[1];
                    if (!pickerIconInFlight.add(pkg)) return v;
                    try {
                    pickerIconPool.execute(() -> {
                        android.graphics.drawable.Drawable icon = null;
                        try {
                            icon = getPackageManager().getApplicationIcon(pkg);
                        } catch (Throwable ignored) {
                            // 单查失败显示占位，不崩。
                        } finally {
                            pickerIconInFlight.remove(pkg);
                        }
                        if (icon == null) return;
                        synchronized (pickerIconCache) { pickerIconCache.put(pkg, icon); }
                        final android.graphics.drawable.Drawable loaded = icon;
                        UiHelper.runOnUiSafe(AddServiceActivity.this, () -> {
                            if (pkg.equals(h.icon.getTag())) h.icon.setImageDrawable(copyDrawable(loaded));
                        });
                    });
                    } catch (java.util.concurrent.RejectedExecutionException ignored) {
                        pickerIconInFlight.remove(pkg);
                        // 页面已销毁、线程池已关：占位图留着即可。
                    }
                }
                return v;
            }
        };
        lvAppPicker.setAdapter(pickerAdapter);
        lvAppPicker.setOnItemClickListener((parent, v, pos, id) -> {
            try {
                if (pos < 0 || pos >= pickerShown.size()) return;
                String[] a = pickerShown.get(pos);
                String oldPackage = appPackage;
                String oldTemplatePackage = templatePackage;
                appPackage = a[1];
                tvAppLabel.setText(a[0] + "，" + a[1]);
                if (etName.getText().toString().trim().isEmpty()) etName.setText(a[0]);
                // 先按旧模板包名认启动命令再重生成（refreshAppTemplateCmd 里
                // 用 templatePackage 认旧命令）；停止命令同理：空着或还是旧
                // 应用的 force-stop 模板才换新包名，手改过的不覆盖。
                refreshAppTemplateCmd();
                String stopCur = etAppStopCmd.getText().toString().trim();
                if (stopCur.isEmpty()
                        || stopCur.equals("cmd activity force-stop " + oldPackage)
                        || stopCur.equals("cmd activity force-stop " + oldTemplatePackage)) {
                    etAppStopCmd.setText("cmd activity force-stop " + appPackage);
                }
                match = appPackage;
                android.util.Log.i("Ayu-go", "应用选择器选中 " + appPackage);
                closeAppPicker();
            } catch (Throwable t) {
                android.util.Log.e("Ayu-go", "应用选择器点选异常", t);
                tvAppPickerStatus.setText("选中失败：" + t.getClass().getSimpleName() + " " + t.getMessage());
            }
        });
        etAppSearch.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int st, int c, int a) {}
            @Override public void onTextChanged(CharSequence s, int st, int b, int c) {}
            @Override public void afterTextChanged(android.text.Editable s) { filterPickerApps(); }
        });
    }

    private static class PickerHolder {
        TextView name;
        TextView pkg;
        android.widget.ImageView icon;
    }

    /** 缓存里的 Drawable 不能直接塞给多行共用：bounds/state 是共享的，
     *  一行改尺寸/状态会串到别的行。每行拿 ConstantState 的新实例。 */
    private static android.graphics.drawable.Drawable copyDrawable(
            android.graphics.drawable.Drawable d) {
        android.graphics.drawable.Drawable.ConstantState cs = d.getConstantState();
        return cs != null ? cs.newDrawable() : d;
    }

    private void filterPickerApps() {
        String q = etAppSearch.getText().toString().trim().toLowerCase(java.util.Locale.ROOT);
        pickerShown.clear();
        for (String[] a : pickerApps) {
            if (q.isEmpty() || a[0].toLowerCase(java.util.Locale.ROOT).contains(q)
                    || a[1].toLowerCase(java.util.Locale.ROOT).contains(q)) pickerShown.add(a);
        }
        pickerAdapter.notifyDataSetChanged();
    }

    private void closeAppPicker() {
        if (appPickerPage != null) appPickerPage.setVisibility(android.view.View.GONE);
    }

    @Override
    protected void onDestroy() {
        if (backCallback != null) {
            if (android.os.Build.VERSION.SDK_INT >= android.os.Build.VERSION_CODES.TIRAMISU) {
                try { getOnBackInvokedDispatcher().unregisterOnBackInvokedCallback(backCallback); } catch (Exception ignored) {}
            }
            backCallback = null;
        }
        // 图标加载线程池是非守护线程，不关会随每次进页面漏一组线程。
        pickerIconPool.shutdownNow();
        synchronized (pickerIconCache) { pickerIconCache.clear(); }
        super.onDestroy();
    }

    @Override
    public void onBackPressed() {
        // API 33 以下回退路径；33+ 走 onCreate 注册的返回回调。
        handleBack();
    }

    private void save() {
        String name = etName.getText().toString().trim();
        String id = etId.getText().toString().trim();
        int kindPos = spKind.getSelectedItemPosition();
        // 按类型取各自表单的字段；该类型不显示的旧字段原样带回不丢。
        String exe, argsText, startCmd, stopCmd, dir, logDir;
        if (kindPos == 1) { // 脚本
            exe = etScriptPath.getText().toString().trim();
            argsText = etScriptArgs.getText().toString();
            startCmd = etScriptStartCmd.getText().toString().trim();
            stopCmd = etScriptStopCmd.getText().toString().trim();
            dir = etScriptDir.getText().toString().trim();
            logDir = etScriptLogDir.getText().toString().trim();
        } else if (kindPos == 2) { // 应用
            exe = editMode ? strExtra("exe") : "";
            argsText = editMode ? strExtra("args") : "";
            startCmd = etAppStartCmd.getText().toString().trim();
            stopCmd = etAppStopCmd.getText().toString().trim();
            dir = editMode ? strExtra("dir") : "";
            logDir = etAppLogDir.getText().toString().trim();
        } else { // 程序
            exe = etExe.getText().toString().trim();
            argsText = etArgs.getText().toString();
            startCmd = etStartCmd.getText().toString().trim();
            stopCmd = etStopCmd.getText().toString().trim();
            dir = etDir.getText().toString().trim();
            logDir = etLogDir.getText().toString().trim();
        }
        if (name.isEmpty()) { toast("请填名称"); return; }
        if (id.isEmpty()) id = UiHelper.slugify(name);
        if (id.isEmpty()) id = "svc-" + System.currentTimeMillis();
        if (!UiHelper.validId(id)) { toast("标识只能用小写字母、数字、- 和 _，且以字母或数字开头"); return; }
        if (kindPos == 2) {
            if (startCmd.isEmpty()) { toast("请先选择应用，或手填启动命令"); return; }
        } else if (exe.isEmpty() && startCmd.isEmpty()) {
            toast(kindPos == 1 ? "请填脚本路径，填了启动命令时可空" : "请填程序路径，填了启动命令时可空");
            return;
        }
        // 探活校验（守护进程还会再校验一遍）。
        int healthPos = spHealthKind.getSelectedItemPosition();
        String healthKind = healthPos == 1 ? "port" : (healthPos == 2 ? "url" : "");
        String healthTarget = etHealthTarget.getText().toString().trim();
        if ("port".equals(healthKind)) {
            try {
                int n = Integer.parseInt(healthTarget);
                if (n < 1 || n > 65535) throw new NumberFormatException();
            } catch (Exception e) { toast("探活端口要填 1-65535 的数字"); return; }
        }
        if ("url".equals(healthKind) && !healthTarget.startsWith("http://") && !healthTarget.startsWith("https://")) {
            toast("探活网址要以 http:// 或 https:// 开头"); return;
        }
        Integer healthIntervalBox = parseHealthInt(etHealthInterval, 60, "探活间隔");
        if (healthIntervalBox == null) return;
        Integer healthFailBox = parseHealthInt(etHealthFailLimit, 3, "探活连续失败次数");
        if (healthFailBox == null) return;
        int healthInterval = healthIntervalBox;
        int healthFail = healthFailBox;
        if (healthInterval < 1 || healthInterval > 3600) { toast("探活间隔要在 1-3600 秒之间"); return; }
        if (healthFail < 1 || healthFail > 100) { toast("探活连续失败次数要在 1-100 之间"); return; }
        String condStart = etCondTimeStart.getText().toString().trim();
        String condEnd = etCondTimeEnd.getText().toString().trim();
        if (condStart.isEmpty() != condEnd.isEmpty()) { toast("定时运行的开始和结束时间要一起填"); return; }
        if (!condStart.isEmpty() && (!validHHMM(condStart) || !validHHMM(condEnd))) {
            toast("定时运行时间要写成 HH:MM，比如 08:00"); return;
        }
        if (!condStart.isEmpty() && condStart.equals(condEnd)) {
            toast("定时运行的开始和结束时间不能相同"); return;
        }

        try {
            JSONObject svc = new JSONObject();
            svc.put("id", id);
            svc.put("name", name);
            svc.put("kind", kindPos == 1 ? "script" : (kindPos == 2 ? "app" : "program"));
            svc.put("exe", exe);
            svc.put("args", UiHelper.splitArgs(argsText));
            svc.put("start_cmd", startCmd);
            svc.put("stop_cmd", stopCmd);
            // 面板地址只在程序表单显示；脚本/应用编辑时原样带回不丢。
            svc.put("url", kindPos == 0 ? etPanelUrl.getText().toString().trim() : url);
            if (editMode) svc.put("port", port);
            String matchText = kindPos == 0 ? etMatch.getText().toString().trim() : match;
            if (editMode || !matchText.isEmpty()) svc.put("match", matchText);
            svc.put("dir", dir);
            svc.put("log_dir", logDir);
            svc.put("auto", cbAuto.isChecked());
            // 探活重启需要崩溃守护：开了探活就联动打开，避免探活
            // 判定假死后没人拉起。
            boolean restart = cbRestart.isChecked();
            if (!healthKind.isEmpty() && !restart) {
                restart = true;
                cbRestart.setChecked(true);
                toast("已自动打开崩溃守护，探活重启需要它");
            }
            svc.put("restart", restart);
            svc.put("log", cbLog.isChecked());
            if (selectedIcon != null && !selectedIcon.isEmpty() && !SvcIcon.isKnown(selectedIcon)) {
                toast("原图标已不在当前版本里，已按“自动”保存");
                selectedIcon = "";
            }
            svc.put("icon", selectedIcon);
            // 1.0.182 新功能字段全量发送（关掉时发空值清旧配置）。
            svc.put("app_package", kindPos == 2 ? appPackage : "");
            svc.put("app_background", kindPos == 2 && cbAppBackground.isChecked());
            svc.put("app_bg_mode", kindPos == 2 && cbAppBackground.isChecked() && spAppBgMode.getSelectedItemPosition() == 1 ? "service" : "");
            svc.put("app_service_class", kindPos == 2 && cbAppBackground.isChecked()
                    && spAppBgMode.getSelectedItemPosition() == 1
                    ? etAppServiceClass.getText().toString().trim() : "");
            svc.put("health_kind", healthKind);
            svc.put("health_target", healthKind.isEmpty() ? "" : healthTarget);
            svc.put("health_interval_sec", healthInterval);
            svc.put("health_fail_limit", healthFail);
            svc.put("start_after_unlock", cbAfterUnlock.isChecked());
            int depPos = spDepends.getSelectedItemPosition();
            svc.put("depends_on", dependsLoaded
                    ? (depPos > 0 && depPos < dependIds.size() ? dependIds.get(depPos) : "")
                    : pendingDependsOn);
            svc.put("cond_charging", cbCondCharging.isChecked());
            svc.put("cond_wifi_ssid", etCondWifi.getText().toString().trim());
            svc.put("cond_time_start", condStart);
            svc.put("cond_time_end", condEnd);
            // A8-P2-9：校验都过了才上锁——校验失败直接 return 时不能锁，
            // 否则按钮永远点不了。锁在每次完成路径里由 resetSave() 解开。
            if (saving) return;
            saving = true;
            if (btnSave != null) btnSave.setEnabled(false);
            final String fid = id;
            final android.content.Context saveCtx = getApplicationContext();
            new Thread(() -> {
                try {
                    DaemonClient c = UiHelper.clientFromPrefs(saveCtx);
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
                            UiHelper.showSolidDialog(dlg);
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


    private String strExtra(String key) {
        String v = getIntent().getStringExtra(key);
        return v == null ? "" : v;
    }

    /** 三种类型分开表单：只显示当前类型的字段卡，共用卡常显。 */
    private void showKindGroup(int pos) {
        findViewById(R.id.group_program).setVisibility(pos == 0 ? android.view.View.VISIBLE : android.view.View.GONE);
        findViewById(R.id.group_script).setVisibility(pos == 1 ? android.view.View.VISIBLE : android.view.View.GONE);
        findViewById(R.id.group_app).setVisibility(pos == 2 ? android.view.View.VISIBLE : android.view.View.GONE);
    }

    /** 按后台模式刷新模板启动命令；用户手改过命令就不覆盖。
     *  认模板用 templatePackage/templateServiceClass（命令生成时的包名与
     *  类名）：重选应用后 appPackage 已是新包名，拿新包名认旧命令永远
     *  认不出、命令就停在旧应用上；包名/类名变了且旧命令是旧模板时，
     *  按当前包名/类名重生成，并把模板记录更新到当前值。 */
    private void refreshAppTemplateCmd() {
        if (!appTemplateReady || appPackage.isEmpty() || etAppStartCmd == null) return;
        String cur = etAppStartCmd.getText().toString().trim();
        String cls = etAppServiceClass.getText().toString().trim();
        boolean oldTemplate = AppCmdGen.isTemplateCmd(cur, templatePackage, templateServiceClass);
        boolean curTemplate = AppCmdGen.isTemplateCmd(cur, appPackage, cls);
        if (!oldTemplate && !curTemplate) return;
        if (!cbAppBackground.isChecked()) {
            etAppStartCmd.setText(AppCmdGen.foregroundCmd(appPackage));
        } else if (spAppBgMode.getSelectedItemPosition() == 1) {
            // 包名换了、类名还是旧应用探测/填写的：旧类名对新应用多半
            // 不存在，先按新包名重新探测，探测不到才保留手填值提示。
            if (!appPackage.equals(templatePackage) && !templatePackage.isEmpty()
                    && cls.equals(templateServiceClass) && !cls.isEmpty()) {
                String detected = detectForegroundService(appPackage);
                if (!detected.isEmpty()) {
                    cls = detected;
                } else {
                    toast("没探测到新应用的前台服务入口，请确认服务类名");
                }
            }
            if (cls.isEmpty()) cls = detectForegroundService(appPackage);
            if (cls.isEmpty()) {
                toast("没探测到前台服务入口，请手填服务类名");
                return;
            }
            if (!cls.equals(etAppServiceClass.getText().toString().trim())) {
                syncingServiceClass = true;
                etAppServiceClass.setText(cls);
                syncingServiceClass = false;
            }
            etAppStartCmd.setText(AppCmdGen.serviceCmd(appPackage, cls));
        } else {
            etAppStartCmd.setText(AppCmdGen.homeCmd(appPackage));
        }
        templatePackage = appPackage;
        templateServiceClass = etAppServiceClass.getText().toString().trim();
    }

    /** 自动探测应用的前台服务类名：声明了 foregroundServiceType
     *  的服务优先，其次导出的服务。探测不到返回空串。 */
    private String detectForegroundService(String pkg) {
        try {
            android.content.pm.PackageInfo pi = getPackageManager().getPackageInfo(pkg,
                    android.content.pm.PackageManager.GET_SERVICES);
            if (pi.services == null) return "";
            String fallback = "";
            for (android.content.pm.ServiceInfo si : pi.services) {
                String name = si.name;
                if (name == null) continue;
                // 只剥 "包名." 前缀：包名互为前缀时（com.foo 与
                // com.foobar.Svc）原来会把类名截错。
                if (name.startsWith(pkg + ".")) name = name.substring(pkg.length());
                if (android.os.Build.VERSION.SDK_INT >= 29 && si.getForegroundServiceType() != 0) {
                    return name;
                }
                if (fallback.isEmpty() && si.exported) fallback = name;
            }
            return fallback;
        } catch (Throwable t) {
            android.util.Log.w("Ayu-go", "探测前台服务入口失败：" + pkg, t);
            return "";
        }
    }

    /** 探活数字：留空用默认，填了非数字就拒绝保存，不静默换成默认值。 */
    private Integer parseHealthInt(EditText et, int def, String label) {
        String s = et.getText().toString().trim();
        if (s.isEmpty()) return def;
        try {
            return Integer.parseInt(s);
        } catch (Exception e) {
            toast(label + "请填数字");
            return null;
        }
    }

    private static boolean validHHMM(String s) {
        // 严格两位数字：parseInt 会放行 "+8:00" 这类写法，
        // 守护进程只认 HH:MM，存下去会被它拒。
        if (s.length() != 5 || s.charAt(2) != ':') return false;
        for (int i = 0; i < 5; i++) {
            if (i == 2) continue;
            char c = s.charAt(i);
            if (c < '0' || c > '9') return false;
        }
        int h = (s.charAt(0) - '0') * 10 + (s.charAt(1) - '0');
        int m = (s.charAt(3) - '0') * 10 + (s.charAt(4) - '0');
        return h <= 23 && m <= 59;
    }

    /** 依赖服务下拉：从守护进程报告列现有服务（排除自己）。 */
    private void loadDependsOptions() {
        dependIds = new java.util.ArrayList<>();
        dependIds.add("");
        ArrayAdapter<String> a = new ArrayAdapter<>(this,
                R.layout.spinner_item, new String[]{"不依赖"});
        a.setDropDownViewResource(R.layout.spinner_dropdown_item);
        spDepends.setAdapter(a);
        final String selfId = getIntent().getStringExtra("id");
        final android.content.Context appCtx = getApplicationContext();
        new Thread(() -> {
            try {
                JSONObject rep = UiHelper.clientFromPrefs(appCtx).report();
                org.json.JSONArray svcs = rep.optJSONArray("services");
                java.util.List<String> names = new java.util.ArrayList<>();
                java.util.List<String> ids = new java.util.ArrayList<>();
                names.add("不依赖"); ids.add("");
                if (svcs != null) {
                    for (int i = 0; i < svcs.length(); i++) {
                        JSONObject sv = svcs.optJSONObject(i);
                        if (sv == null) continue;
                        String sid = sv.optString("id", "");
                        if (sid.isEmpty() || sid.equals(selfId)) continue;
                        ids.add(sid);
                        names.add(sv.optString("name", sid));
                    }
                }
                UiHelper.runOnUiSafe(this, () -> {
                    dependsLoaded = true;
                    dependIds = ids;
                    ArrayAdapter<String> na = new ArrayAdapter<>(this,
                            R.layout.spinner_item, names);
                    na.setDropDownViewResource(R.layout.spinner_dropdown_item);
                    spDepends.setAdapter(na);
                    int sel = ids.indexOf(pendingDependsOn);
                    if (sel > 0) {
                        spDepends.setSelection(sel);
                    } else if (!pendingDependsOn.isEmpty()) {
                        // 原依赖的服务已不存在：保存会被守护进程拒绝，
                        // 这里按“不依赖”显示并明说，不静默带回失效 id。
                        toast("原依赖的服务已不存在，已按不依赖处理");
                        pendingDependsOn = "";
                    }
                });
            } catch (Exception e) {
                // 守护进程没起来时下拉只有“不依赖”，保存时 pendingDependsOn 原样带回。
                android.util.Log.w("Ayu-go", "依赖下拉加载失败，保存时原样带回原依赖", e);
            }
        }).start();
    }

    /** 应用选择器（1.0.185 改 root 通道优先）：整页能打开、逗留
     * 一下自动返回上一层，返回发生在后台读取期间。原读取先走
     * queryIntentActivities/getInstalledApplications 批量 binder
     * 查询，应用很多时可能抛 TransactionTooLargeException 等
     * Error 级异常（catch Exception 抓不住）或进程被系统杀。
     * 现在第一路走已验证可靠的 root 通道 pm list packages -3，
     * 名称逐个单查；root 读不到再退非 root 直接跑 pm 命令。
     * 彻底去掉批量 binder 查询。全路径 catch Throwable，异常
     * 写进页面状态与 files/picker.log，不许进程死掉返回。 */
    private void openAppPicker() {
        String lastErr = "";
        try {
            pickerLog("打开选择页");
            lastErr = lastPickerError();
            appPickerPage.setVisibility(android.view.View.VISIBLE);
            appPickerPage.bringToFront();
            if (!pickerApps.isEmpty()) {
                // 本页内已读过：直接复用，不再跑一遍 su pm + 逐个查名称。
                appPickerPage.setVisibility(android.view.View.VISIBLE);
                appPickerPage.bringToFront();
                tvAppPickerStatus.setText("共 " + pickerApps.size() + " 个应用，点选后自动填好命令");
                filterPickerApps();
                return;
            }
            tvAppPickerStatus.setText("正在读取已装应用…"
                    + (lastErr.isEmpty() ? "" : "\n上次异常：" + lastErr));
            pickerApps.clear();
            pickerShown.clear();
            pickerAdapter.notifyDataSetChanged();
        } catch (Throwable t) {
            pickerLog("打开选择页异常 " + t.getClass().getName() + ": " + t.getMessage());
            try { toast("选择应用打开失败：" + t.getMessage()); } catch (Throwable ignored) {}
            return;
        }
        new Thread(() -> {
            java.util.List<String[]> apps = new java.util.ArrayList<>();
            StringBuilder errors = new StringBuilder();
            try {
                // 第一路：root 通道 pm list packages -3（第三方应用）。
                java.util.List<String> pkgs = new java.util.ArrayList<>();
                try {
                    String out = DaemonManager.runSu("pm list packages -3", 20);
                    pkgs = AppPickerParse.parsePmList(out, getPackageName());
                    pickerLog("root pm list -3 读到 " + pkgs.size() + " 个");
                    if (pkgs.isEmpty()) {
                        out = DaemonManager.runSu("pm list packages", 20);
                        pkgs = AppPickerParse.parsePmList(out, getPackageName());
                        pickerLog("root pm list 全部读到 " + pkgs.size() + " 个");
                    }
                    if (pkgs.isEmpty()) errors.append("root 读取包列表读到 0 个；");
                } catch (Throwable t) {
                    pickerLog("root 读取异常 " + t.getClass().getName() + ": " + t.getMessage());
                    errors.append("root 读取失败：").append(t.getClass().getSimpleName())
                            .append(" ").append(t.getMessage()).append("；");
                }
                // 第二路：非 root 直接跑 pm 命令（不经批量 binder）。
                if (pkgs.isEmpty()) {
                    try {
                        String out = runPmDirect();
                        pkgs = AppPickerParse.parsePmList(out, getPackageName());
                        pickerLog("直接 pm list 读到 " + pkgs.size() + " 个");
                        if (pkgs.isEmpty()) errors.append("直接 pm 读取读到 0 个；");
                    } catch (Throwable t) {
                        pickerLog("直接 pm 读取异常 " + t.getClass().getName() + ": " + t.getMessage());
                        errors.append("直接 pm 读取失败：").append(t.getClass().getSimpleName())
                                .append(" ").append(t.getMessage()).append("；");
                    }
                }
                // 名称逐个单查，单查失败只跳过名称、显示包名。
                android.content.pm.PackageManager pm = null;
                try { pm = getPackageManager(); } catch (Throwable ignored) {}
                for (String pkg : pkgs) {
                    String label = pkg;
                    if (pm != null) {
                        try {
                            CharSequence l = pm.getApplicationLabel(pm.getApplicationInfo(pkg, 0));
                            if (l != null && l.length() > 0) label = l.toString();
                        } catch (Throwable ignored) {
                        }
                    }
                    apps.add(new String[]{label, pkg});
                }
                apps.sort((a, b) -> a[0].compareToIgnoreCase(b[0]));
                pickerLog("读取完成共 " + apps.size() + " 个应用");
            } catch (Throwable t) {
                pickerLog("读取异常 " + t.getClass().getName() + ": " + t.getMessage());
                errors.append("读取异常：").append(t.getClass().getSimpleName())
                        .append(" ").append(t.getMessage()).append("；");
            }
            final String errorText = errors.toString();
            try {
                UiHelper.runOnUiSafe(this, () -> {
                    try {
                        pickerApps.clear();
                        pickerApps.addAll(apps);
                        filterPickerApps();
                        if (apps.isEmpty()) {
                            tvAppPickerStatus.setText("没读到已装应用。\n" + errorText
                                    + "\n可以返回后手填启动命令：cmd activity start -a android.intent.action.MAIN -c android.intent.category.LAUNCHER -p 包名");
                        } else {
                            tvAppPickerStatus.setText("共 " + apps.size() + " 个应用，点选后自动填好命令");
                        }
                        pickerLog("列表刷新 " + apps.size() + " 个");
                    } catch (Throwable t) {
                        pickerLog("列表刷新异常 " + t.getClass().getName() + ": " + t.getMessage());
                        try {
                            tvAppPickerStatus.setText("列表显示失败：" + t.getClass().getSimpleName()
                                    + " " + t.getMessage());
                        } catch (Throwable ignored) {}
                    }
                });
            } catch (Throwable t) {
                pickerLog("回主线程异常 " + t.getClass().getName() + ": " + t.getMessage());
            }
        }).start();
    }

    /** 非 root 直接执行 pm list packages -3，超时 15 秒。 */
    private String runPmDirect() throws Exception {
        Process proc = new ProcessBuilder("pm", "list", "packages", "-3")
                .redirectErrorStream(true).start();
        StringBuilder sb = new StringBuilder();
        Thread pump = new Thread(() -> {
            try (java.io.BufferedReader br = new java.io.BufferedReader(
                    new java.io.InputStreamReader(proc.getInputStream()))) {
                String line;
                while ((line = br.readLine()) != null) {
                    synchronized (sb) {
                        if (sb.length() < 1048576) sb.append(line).append("\n");
                    }
                }
            } catch (Throwable ignored) {}
        });
        pump.setDaemon(true);
        pump.start();
        if (!proc.waitFor(15, java.util.concurrent.TimeUnit.SECONDS)) {
            proc.destroyForcibly();
            throw new Exception("pm 命令超时");
        }
        pump.join(2000);
        synchronized (sb) { return sb.toString(); }
    }

    /** 选择器日志：写 files/picker.log 并同步 logcat，方便定位。 */
    private void pickerLog(String msg) {
        try { android.util.Log.i("Ayu-go", "应用选择器 " + msg); } catch (Throwable ignored) {}
        // 主线程/读取线程都会写：同步防 append 与截断互相踩。
        synchronized (PICKER_LOG_LOCK) {
        try {
            java.io.File f = new java.io.File(getFilesDir(), "picker.log");
            if (f.length() > 65536) {
                // 超 64KB 只留后半，避免无限长。
                byte[] all = java.nio.file.Files.readAllBytes(f.toPath());
                java.nio.file.Files.write(f.toPath(),
                        java.util.Arrays.copyOfRange(all, all.length / 2, all.length));
            }
            String line = new java.text.SimpleDateFormat("MM-dd HH:mm:ss", java.util.Locale.ROOT)
                    .format(new java.util.Date()) + " " + msg + "\n";
            java.nio.file.Files.write(f.toPath(), line.getBytes(java.nio.charset.StandardCharsets.UTF_8),
                    java.nio.file.StandardOpenOption.CREATE, java.nio.file.StandardOpenOption.APPEND);
        } catch (Throwable ignored) {}
        }
    }

    /** 上次选择器异常记录（picker.log 里最近一行带异常的），没有返回空。 */
    private String lastPickerError() {
        try {
            java.io.File f = new java.io.File(getFilesDir(), "picker.log");
            if (!f.exists()) return "";
            java.util.List<String> lines = java.nio.file.Files.readAllLines(
                    f.toPath(), java.nio.charset.StandardCharsets.UTF_8);
            for (int i = lines.size() - 1; i >= 0; i--) {
                String l = lines.get(i);
                if (l.contains("异常") || l.contains("失败")) return l.trim();
                if (l.contains("读取完成")) return "";
            }
        } catch (Throwable ignored) {}
        return "";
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
        String name = etName.getText().toString().trim();
        String key = selectedIcon + "\u0000" + name + "\u0000"
                + etId.getText().toString().trim();
        if (key.equals(iconPreviewKey)) return;
        iconPreviewKey = key;
        iconPreview.removeAllViews();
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
            return "letter".equals(dispIcon) ? "自动，首字母" : "自动，" + dispIcon;
        }
        if ("letter".equals(selectedIcon)) return "首字母";
        if ("none".equals(selectedIcon)) return "无";
        return selectedIcon;
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
