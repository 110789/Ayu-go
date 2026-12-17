package com.ayugo.manager;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.os.Bundle;
import android.util.Log;
import android.view.View;
import android.widget.Button;
import android.widget.FrameLayout;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

/**
 * Ayu-go 原生 App 主界面：服务 / 定时任务 / 设置 三页。
 * 所有管理走 su 桥 IPC（DaemonClient），不经过网络、不开端口。
 * 守护进程由 App 以 root 身份拉起并接管同一份配置（见 DaemonManager）。
 */
public class MainActivity extends Activity {

    // 1.0.219：职责拆分——控制器只经 host 回调共享状态，彼此不直接访问内部变量；
    // MainActivity 只负责页面初始化、生命周期协调与控制器装配（设置/更新/导入导出仍在此）。
    final DashboardController dashboard = new DashboardController(this);
    final ServiceDragController serviceDrag = new ServiceDragController(new ServiceDragController.Host() {
        public android.app.Activity context() { return MainActivity.this; }
        public Models.Report report() { return report; }
        public LinearLayout servicesContainer() { return servicesContainer; }
        public android.widget.ScrollView mainScroll() { return mainScroll; }
        public DaemonClient client() { return client; }
        public android.os.Handler uiHandler() { return uiHandler; }
        public int touchSlop() { return touchSlop; }
        public int dp(float v) { return MainActivity.this.dp(v); }
        public void toast(String s) { MainActivity.this.toast(s); }
        public void renderServices() { serviceList.renderServices(); }
        public void refreshReport(boolean silent) { serviceStatus.refreshReport(silent); }
    });
    final ServiceListController serviceList = new ServiceListController(this, serviceDrag);
    final ServiceStatusController serviceStatus = new ServiceStatusController(this);
    final ServiceActionController serviceAction = new ServiceActionController(this);
    final EventController event = new EventController(this);
    final SettingsController settings = new SettingsController(this);
    final AppUpdateController appUpdate = new AppUpdateController(this);
    final ConfigTransferController configTransfer = new ConfigTransferController(this);

    static final String TAG = "Ayu-go";
    static final String PREFS = "ayu_native";
    // 1.0.132：即时启动（stale-while-revalidate）——上次 live 报告的缓存文件
    //（App 私有目录），下次冷启动先画它，再等 live 报告来替换。
    static final String LAST_REPORT_FILE = "last_report.json";
    /** 导入配置的文件选择器请求码（ACTION_OPEN_DOCUMENT 选 .json）。 */
    static final int IMPORT_CONFIG_REQ = 1001;
    /** 导出配置的保存选择器请求码（ACTION_CREATE_DOCUMENT 存 .json）。 */
    static final int EXPORT_CONFIG_REQ = 1002;
    /** 在线更新（1.0.158）：被忽略的版本号（tag，不带 v，存 SharedPreferences）。
     *  忽略后手动再查同一版只报“已是最新版本”，出现更新的版再提示。 */
    static final String IGNORED_UPDATE_KEY = "ignored_update_version";
    /** 在线更新：系统“安装未知应用”设置页的请求码；回来后若已允许就继续安装。 */
    static final int UNKNOWN_APP_SOURCES_REQ = 1003;
    /** 在线更新：下载中的 APK 文件名（App 缓存目录，装完即删）。 */
    static final String UPDATE_APK_NAME = "Ayu-go-update.apk";
    // 1.0.153：工作/开机二进制是同一份 DE 文件（DaemonManager.DE_BIN），
    // BOOT_BIN（/data/local/tmp/Ayu-go）已废弃，不再单独同步一份。
    static final String BOOT_SCRIPT = "/data/adb/service.d/ayu-go.sh";
    // J9-P2-2：AddServiceActivity 的重启线程完成时置位（成功或失败都置，
    // 值为完成时的时间戳）；onResume 收到就清掉并刷新到最终态。8 秒延时
    // 刷新仍保留作兜底。
    public static volatile long restartCompletedAt = 0;
    // J9-P2-4：开机二进制同步互斥（MainActivity 与 UpgradeReceiver 共用静态
    // 方法，锁也共用）：已有同步在跑时后来者直接跳过，别两个线程同时解包/写脚本。
    static final java.util.concurrent.atomic.AtomicBoolean bootSyncRunning =
            new java.util.concurrent.atomic.AtomicBoolean(false);

    volatile DaemonClient client;
    /** 在线更新（1.0.158）：等用户去开“安装未知应用”时暂存的已下载 APK，回来后继续安装。 */
    java.io.File pendingUpdateApk;
    volatile String rootDir = "";
    volatile String lastConfigPath = "";
    Models.Report report;
    // 当前 report 是不是冷启动的缓存报告（live 还没到）：缓存态主页异常卡的
    // 重启按钮禁用，别拿旧状态发命令；live 报告一到 applyReport 清掉。
    boolean reportFromCache = false;
    int currentTab; // 1.0.138：0 主页 1 服务 2 任务 3 设置（默认 0）

    TextView statusText;
    TextView ksuStatusTitle, ksuStatusSub;
    // 1.0.138：主页状态卡只剩版本行与 PID 行（只在守护进程在跑时显示，
    // 服务数/任务数/内存搬到下面的信息卡）；圆环是满弧 + 勾的绿环，不再按运行数画比例。
    TextView homeStatusVersion;
    View ksuStatusCard, homeStatusMetrics;
    RingView homeStatusRing; // 1.0.207：状态卡右下角大对勾圆环（半出界）
    // 1.0.138：主页信息卡四行（服务/定时任务/运行时长/内存）+ 服务页筛选 pill；
    // 设置页守护进程摘要（“运行中”/“已退出”，取代旧的右上徽标）+ 管理目录/监督间隔行 + 版本脚。
    TextView homeSvcValue, homeTaskValue, homeUptimeValue, homeMemValue;
    TextView homeSvcTotal, homeTaskTotal;
    TextView filterRunning, filterStopped;
    TextView settingsDaemonSummary, settingsRootValue, settingsConfigValue;
    TextView settingsIntervalValue;
    LinearLayout pageHome, pageServices, pageTasks, pageSettings, statusBar;
    // 没重试按钮的提示 3 秒后自己关（1.0.54 起）：只留一个 Runnable 反复用，显示新提示先撤掉旧的定时。
    // 1.0.99：原来只关条不放回 + 钮，3 秒提示消失后 + 钮一直没了，要切页才回来；
    // 现在直接走 hideStatus()（它关条 + 按当前页放回 + 钮）。不能在这里直接写 fabAdd/currentTab，
    // 它们在类里声明在后面，字段初始化器里引用会报 illegal forward reference。
    final Runnable hideStatusRunnable = () -> event.hideStatus();
    LinearLayout servicesContainer, tasksContainer;
    LinearLayout homeAlertContainer, homeNextContainer;
    // 1.0.138：底栏 4 页——主页(0) / 服务(1) / 定时任务(2) / 设置(3)。
    LinearLayout tabHome, tabServices, tabTasks, tabSettings;
    ImageView tabHomeIcon, tabServicesIcon, tabTasksIcon, tabSettingsIcon;
    TextView tabHomeLabel, tabServicesLabel, tabTasksLabel, tabSettingsLabel;
    // 底栏选中项的灰 pill：一块独立的 pill，点按直接落到选中页签下面，
    // 不滑动、不拖动（毛玻璃底 bg_nav_container 保留）。
    View tabIndicator;
    FrameLayout navContainer;
    Button btnStatusAction;
    View fabAdd;
    // 1.0.113：FAB 显隐改回方向式（下滑隐藏、上滑显示）：下滚超过 4px 藏，
    // 上滚超过 4px 或回到顶部就显示；4px 以内算抖动，不动。
    // fabScrollHidden = 下滑后 FAB 应藏起来；最终显隐还要看页签（设置页不显示）
    // 与状态条（状态条在时不显示），见 updateFabVisibility()。
    boolean fabScrollHidden = false;
    boolean fabShown = true; // FAB 当前是不是显示着（动画状态，避免重复起动画）
    // 1.0.138：配置目录与监督间隔的输入框不再摆在设置页上，改成箭头行 + 弹窗；
    // 弹窗里的 EditText 是局部变量（见 showDirDialog/showIntervalDialog），这里不再留字段。
    TextView tvNotifyHint;
    Switch swDaemon;
    Switch swAutostart;
    // 后台把开关推回某个值时置位，监听里看到就只同步显示、不再触发动作
    //（免得 setChecked 回调把 bootstrap/quit/setAutostart 又跑一遍）。
    boolean suppressDaemonSwitch = false;
    boolean suppressAutostartSwitch = false;
    // 用户对守护进程的意图（设置页开关的真实状态）：开=true、关=false。
    // bootstrap 进行中用户拨了关，成功回调看到它就不会再把开关推回开，
    // 而是把刚连上的守护进程直接退出。默认 true：启动时就要拉起守护进程。
    // volatile：quit 线程发命令前要紧贴着重读它（J9-P2-1），不能读到旧值。
    volatile boolean daemonWanted = true;
    // 开机自启当前显示状态（与 swAutostart 同步）：先按 autostart_cached 显示，
    // refreshAutostartState 后台核对后再纠正。
    boolean autostartOn = false;
    boolean autostartBusy = false;
    volatile boolean bootstrapping = false;
    // A7-P2-13：排队中的 bootstrap（in-flight 的 bootstrap 完成后用它再跑一次，
    // 免得 doSaveDir 末尾的 bootstrap(dir) 被 bootstrapping==true 静默吞掉）。
    // pendingBootstrapRoot 为 null 表示“用存下的目录”；新请求到来时覆盖旧的排队项，
    // 但 A8-P2-10 例外：空目录的排队请求不能覆盖已排队的显式目录请求。
    volatile boolean pendingBootstrap = false;
    volatile String pendingBootstrapRoot = null;
    volatile boolean pendingBootstrapQuiet = false;
    // J9-P2-11/O-4：排队的 bootstrap 是不是 onResume 的静默重试——在途尝试
    // 已失败时，静默重试的排队项直接丢掉，不背靠背再跑一轮；显式请求照常跑。
    volatile boolean pendingBootstrapSilentRetry = false;
    // J9-P2-11/O-4：下一次 bootstrap() 是不是 onResume 的静默重试（调用方
    // 在调 bootstrap 之前置位，bootstrap 入口处取走）。
    volatile boolean nextSilentRetry = false;
    // J9-P2-11/O-4：上次静默重试失败的时间（毫秒）；5 分钟内失败过，
    // onResume 就跳过这次静默重连。显式点重试不受它管。
    volatile long lastSilentRetryFailedAt = 0;
    static final long SILENT_RETRY_BACKOFF_MS = 5 * 60 * 1000;
    // J9-P2-9：最近一次报告里的 alarm_dead（守护进程告警循环已死）。
    // 1.0.139：守护进程启动时刻（elapsedRealtime 轴毫秒），按 PID 缓存。
    // 运行时长按它算，不再用开机时长减 60 秒估。-1 = 还没读到。
    volatile long daemonStartElapsedMs = -1;
    volatile int daemonStartPid = -1;
    volatile boolean daemonStartReading = false; // 正在后台读 /proc，防重复发 su
    volatile long daemonStartRetryAtMs = 0; // 读失败后最早可重试的时刻（防 su 风暴）
    // 1.0.66：当前展开操作按钮的服务 id（同一时间只展开一张卡）；null = 全部收起。
    // renderServices() 每次刷新重建视图，展开状态靠这个字段留住，不随刷新丢掉。
    // 1.0.137：当前展开操作按钮的任务 id（和服务卡的 serviceList.expandedSvcId 一样，同一时间只展开一张卡）；null = 全部收起。
    // renderTasks() 每次刷新重建视图，展开状态靠这个字段留住，不随刷新丢掉。
    android.widget.ScrollView mainScroll;
    // 1.0.69：主线程 Handler（点图标启停延时发命令用；不能用图标自己的 postDelayed，
    // 列表重建时图标会被 detach、回调会被取消，命令就永远发不出去了）。
    final android.os.Handler uiHandler = new android.os.Handler(android.os.Looper.getMainLooper());
    // 密度构造后取一次缓存（dp() 在建卡时被调几百次，不再每次查 DisplayMetrics）；
    // 深浅/密度变化都会重建 Activity，缓存不会过期。
    float density = 1f;
    int touchSlop = 0;
    // 服务/任务列表只在所在页可见时重建：不在该页时只记脏，
    // 切过去再建（原来每次刷新两张列表全重建，哪怕用户在主页）。
    // 正在执行的命令（cmd+args）：防连点重复发 restart/task.run 等。
    final java.util.Set<String> cmdsInFlight =
            java.util.Collections.synchronizedSet(new java.util.HashSet<>());
    // 点图标启停的 300ms 延时命令（key = svc:<id> / task:<id>）：延时内再点
    // 同一图标就取消这一笔，不发命令。按 id 存，列表重建换了图标视图也认得。
    final java.util.HashMap<String, Runnable> pendingIconToggles =
            new java.util.HashMap<>();
    // 开机自启状态检查节流：进设置页/bootstrap 成功都会触发，
    // 原来每次都跑 su + 同步门哈希；15 秒内查过就跳过，检查中不重入。
    volatile boolean autostartCheckRunning = false;
    volatile long lastAutostartCheckMs = 0;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        // 1.0.70：主题切换会重建 Activity，恢复筛选与展开状态（B8）。
        if (savedInstanceState != null) {
            serviceList.svcFilter = savedInstanceState.getInt("serviceList.svcFilter", 1);
            // 1.0.114：两格是严格二态开关，没有“全部”态；越界值钳回 1。
            if (serviceList.svcFilter != 1 && serviceList.svcFilter != 2) serviceList.svcFilter = 1;
            serviceList.expandedSvcId = savedInstanceState.getString("serviceList.expandedSvcId");
            serviceList.expandedTaskId = savedInstanceState.getString("serviceList.expandedTaskId");
            currentTab = savedInstanceState.getInt("currentTab", 0);
            String pendingApk = savedInstanceState.getString("pendingUpdateApk");
            if (pendingApk != null) pendingUpdateApk = new java.io.File(pendingApk);
            if (currentTab < 0 || currentTab > 3) currentTab = 0;
        }
        UiHelper.applyTheme(this);
        density = getResources().getDisplayMetrics().density;
        touchSlop = android.view.ViewConfiguration.get(this).getScaledTouchSlop();
        setContentView(R.layout.activity_main);
        UiHelper.setupEdgeToEdge(this);
        UiHelper.applyInsets(findViewById(R.id.root_layout));

        ksuStatusTitle = findViewById(R.id.ksu_status_title);
        ksuStatusSub = findViewById(R.id.ksu_status_sub);
        homeStatusVersion = findViewById(R.id.home_status_version);
        ksuStatusCard = findViewById(R.id.ksu_status_card);
        homeStatusMetrics = findViewById(R.id.home_status_metrics);
        homeStatusRing = findViewById(R.id.home_status_ring);
        if (homeStatusRing != null) { homeStatusRing.setGreen(true); homeStatusRing.setProgress(1f, true); }
        homeSvcValue = findViewById(R.id.home_svc_value);
        homeSvcTotal = findViewById(R.id.home_svc_total);
        homeTaskValue = findViewById(R.id.home_task_value);
        homeTaskTotal = findViewById(R.id.home_task_total);
        homeUptimeValue = findViewById(R.id.home_uptime_value);
        homeMemValue = findViewById(R.id.home_mem_value);
        filterRunning = findViewById(R.id.filter_running);
        filterStopped = findViewById(R.id.filter_stopped);
        settingsDaemonSummary = findViewById(R.id.settings_daemon_summary);
        settingsRootValue = findViewById(R.id.settings_root_value);
        settingsConfigValue = findViewById(R.id.settings_config_value);
        settingsIntervalValue = findViewById(R.id.settings_interval_value);
        // 1.0.139：软件版本号不显示（用户不要），设置页底的小字已删，这里不再从清单取版本。
        statusText = findViewById(R.id.status_text);
        statusBar = findViewById(R.id.status_bar);
        pageHome = findViewById(R.id.page_home);
        pageServices = findViewById(R.id.page_services);
        pageTasks = findViewById(R.id.page_tasks);
        pageSettings = findViewById(R.id.page_settings);
        homeAlertContainer = findViewById(R.id.home_alert_container);
        homeNextContainer = findViewById(R.id.home_next_container);
        servicesContainer = findViewById(R.id.services_container);
        tasksContainer = findViewById(R.id.tasks_container);
        tabHome = findViewById(R.id.tab_home);
        tabServices = findViewById(R.id.tab_services);
        tabTasks = findViewById(R.id.tab_tasks);
        tabSettings = findViewById(R.id.tab_settings);
        tabHomeIcon = findViewById(R.id.tab_home_icon);
        tabServicesIcon = findViewById(R.id.tab_services_icon);
        tabTasksIcon = findViewById(R.id.tab_tasks_icon);
        tabSettingsIcon = findViewById(R.id.tab_settings_icon);
        tabHomeLabel = findViewById(R.id.tab_home_label);
        tabServicesLabel = findViewById(R.id.tab_services_label);
        tabTasksLabel = findViewById(R.id.tab_tasks_label);
        tabSettingsLabel = findViewById(R.id.tab_settings_label);
        tabIndicator = findViewById(R.id.tab_indicator);
        navContainer = findViewById(R.id.nav_container);
        // 布局完再按当前页签给指示块定尺寸和位置（量不到宽高时不硬来）。
        if (navContainer != null) navContainer.post(() -> placeTabIndicator());
        btnStatusAction = findViewById(R.id.btn_status_action);
        fabAdd = findViewById(R.id.fab_add);
        tvNotifyHint = findViewById(R.id.tv_notify_hint);

        rootDir = prefs().getString("root_dir", "");
        if (rootDir == null) rootDir = "";
        // 1.0.139：上次读到的守护进程启动时刻（pid → elapsedRealtime 轴毫秒），
        // 读到过就直接用，首屏不用等 su；PID 对不上时 updateHomeUptime 会重读。
        daemonStartPid = prefs().getInt("daemon_start_pid", -1);
        daemonStartElapsedMs = prefs().getLong("daemon_start_elapsed_ms", -1);

        tabHome.setOnClickListener(v -> showTab(0));
        tabServices.setOnClickListener(v -> showTab(1));
        tabTasks.setOnClickListener(v -> showTab(2));
        tabSettings.setOnClickListener(v -> showTab(3));
        if (navContainer != null) {
            // 横竖屏切换不重建 Activity（configChanges 已声明），容器宽度变了
            // pill 的尺寸/位置要按新宽度直接重定（无动画）。
            navContainer.addOnLayoutChangeListener((v, l, t, r, b, ol, ot, orr, ob) -> {
                if ((r - l) != (orr - ol)) placeTabIndicator();
            });
        }
        // 悬浮钮按当前页分流（1.0.52 起）：服务页加服务，任务页加任务，主页/设置页不显示。
        if (fabAdd != null) {
            fabAdd.setOnClickListener(v -> {
                if (currentTab == 2) {
                    startActivity(new Intent(this, AddTaskActivity.class));
                } else {
                    startActivity(new Intent(this, AddServiceActivity.class));
                }
            });
        }
        // 1.0.113：FAB 显隐改回方向式（下滑隐藏、上滑显示）：整页共用一个 ScrollView，
        // 四页都在里面；主页和设置页本来就不显示 FAB，滚动回调里直接跳过（onMainScroll 里判）。
        // minSdk 26，setOnScrollChangeListener（API 23+）不用再判版本。
        mainScroll = findViewById(R.id.main_scroll); // 1.0.131：字段，供拖拽时禁滚动与 auto-scroll 用
        if (mainScroll != null) {
            mainScroll.setOnScrollChangeListener((v, scrollX, scrollY, oldScrollX, oldScrollY) ->
                    event.onMainScroll(scrollY, oldScrollY));
        }
        // 1.0.138：主页行。服务/定时任务行跳页；查看日志开 daemon.log；GitHub 跳外部浏览器。
        findViewById(R.id.home_svc_row).setOnClickListener(v -> showTab(1));
        findViewById(R.id.home_task_row).setOnClickListener(v -> showTab(2));
        findViewById(R.id.home_log_row).setOnClickListener(v -> openDaemonLog());
        findViewById(R.id.home_github_row).setOnClickListener(v -> {
            try {
                startActivity(new Intent(Intent.ACTION_VIEW,
                        android.net.Uri.parse("https://github.com/110789/Ayu-go")));
            } catch (Exception e) {
                toast("打不开浏览器：" + e.getMessage());
            }
        });
        // 1.0.139：顶栏刷新按钮已删（用户不要），刷新只走切页/回前台/操作后自动刷。
        // 1.0.114：严格二态开关——点“运行中”就只看运行中的，点“未运行”就只看已停止的，没有回到全部。
        filterRunning.setOnClickListener(v -> {
            serviceList.svcFilter = 1;
            serviceList.setSvcFilterPills();
            serviceList.renderServices();
        });
        filterStopped.setOnClickListener(v -> {
            serviceList.svcFilter = 2;
            serviceList.setSvcFilterPills();
            serviceList.renderServices();
        });
        serviceList.setSvcFilterPills();
        btnStatusAction.setOnClickListener(v -> event.bootstrap());
        // 设置页行：管理目录（1.0.144 起可点改目录，原“配置目录”行已合并进来）/
        // 监督间隔改成弹窗（Miuix 的做法），重新加载配置直接跑 reload。
        // 三行新功能（1.0.144）：日志自动清理 / 检查更新 / 配置导出与导入（1.0.156 起备份已移除）。
        findViewById(R.id.settings_root_row).setOnClickListener(v -> settings.showDirDialog());
        findViewById(R.id.settings_interval_row).setOnClickListener(v -> settings.showIntervalDialog());
        findViewById(R.id.settings_reload_row).setOnClickListener(v -> serviceAction.runCmd("reload"));
        findViewById(R.id.settings_log_cleanup_row).setOnClickListener(v -> settings.showLogCleanupDialog());
        findViewById(R.id.settings_check_update_row).setOnClickListener(v -> appUpdate.showCheckUpdateDialog());
        findViewById(R.id.settings_backup_row).setOnClickListener(v -> configTransfer.showExportImportDialog());
        // 1.0.162：矩形按压晕开（fg_press_tint）已删——真机上按下去会出灰色正方形。
        // 行/页签/筛选 pill 不再盖按压层；卡片与小按钮的圆角版晕开（与元素同弧度）
        // 在 renderServices/renderTasks/smallButton 里另行挂。
        // root 方式发通知要走这个包的通知权限（Android 13+）：没开就弹一次系统授权，
        // 拒绝了也不再追问，守护进程发通知失败只记日志。
        serviceAction.requestNotificationPermission();
        // 设置页守护进程/开机自启是开关控件，点开关或整行都能切换。
        swDaemon = findViewById(R.id.sw_daemon);
        swDaemon.setLayerType(android.view.View.LAYER_TYPE_SOFTWARE, null); // 1.0.74：软件层，免得硬件层残帧拖影
        swDaemon.setOnCheckedChangeListener((v, checked) -> {
            if (suppressDaemonSwitch) return;
            daemonWanted = checked;
            prefs().edit().putBoolean("daemon_wanted", checked).apply();
            // 1.0.74：拨动后拇指立即定在最终位置，不等它滑完。
            swDaemon.jumpDrawablesToCurrentState();
            // 开关拨动不弹浮动提示（开关本身 + 设置页的状态文字已够说明）：
            // 开走静默 bootstrap（不弹“正在连接守护进程…”），关走 quitDaemon。
            if (checked) event.bootstrap(null, true); else settings.quitDaemon();
        });
        // 守护进程开关先按上次记住的状态显示，免得每次进软件都先关后开闪一下；
        // 真实状态仍由后台的 bootstrap 核对后纠正（和开机自启开关一个做法）。
        daemonWanted = prefs().getBoolean("daemon_wanted", true);
        suppressDaemonSwitch = true;
        swDaemon.setChecked(daemonWanted);
        suppressDaemonSwitch = false;
        swDaemon.jumpDrawablesToCurrentState();
        swAutostart = findViewById(R.id.sw_autostart);
        swAutostart.setLayerType(android.view.View.LAYER_TYPE_SOFTWARE, null); // 1.0.74：软件层，免得硬件层残帧拖影
        swAutostart.setOnCheckedChangeListener((v, checked) -> {
            if (suppressAutostartSwitch) return;
            autostartOn = checked;
            // 1.0.74：拨动后拇指立即定在最终位置，不等它滑完。
            swAutostart.jumpDrawablesToCurrentState();
            settings.setAutostart(checked);
        });
        // 开机自启开关先按上次记住的状态显示，免得每次进设置页都先关后开闪一下；
        // 真实状态仍由后台的 settings.refreshAutostartState() 核对后纠正。
        setAutostartDisplay(prefs().getBoolean("autostart_cached", false));
        // 整行可点：点行等同拨开关（走 setChecked，监听照常触发）；
        // 点开关本身时开关吃掉点击，不会和整行重复切换。
        findViewById(R.id.settings_daemon_row).setOnClickListener(v -> {
            if (swDaemon != null) swDaemon.setChecked(!swDaemon.isChecked());
        });
        findViewById(R.id.settings_autostart_row).setOnClickListener(v -> {
            if (swAutostart != null) swAutostart.setChecked(!swAutostart.isChecked());
        });

        showTab(currentTab);
        // 还没有报告（没缓存、live 没到）：主页下半先给空状态，别留一片空白；
        // 缓存/live 报告一到 renderHomeExtras 会把内容换上。
        if (report == null) dashboard.renderHomeExtras(null);
        if (daemonWanted) {
            // 1.0.132：即时启动（stale-while-revalidate）——先画上次存下的报告缓存，
            // 再静默 bootstrap；live 报告一到就替换缓存内容。没缓存/缓存坏了时
            // renderLastReport 返回 false，照旧走不静默的 bootstrap（显示“正在连接守护进程…”）。
            boolean cached = serviceStatus.renderLastReport();
            event.bootstrap(null, cached);
        } else {
            // 守护进程留在关：不拉守护进程，直接显示“已退出”，别白白走一轮 su 拉起 + quit。
            String dir = rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir;
            dashboard.setKsuStatus(2, "守护进程已退出");
            setSettingsDaemon(false, dir, "");
            event.showStatus("守护进程已退出，打开设置页的守护进程开关可以重新拉起。", false);
        }
    }

    SharedPreferences prefs() {
        return getSharedPreferences(PREFS, Context.MODE_PRIVATE);
    }

    // 没有定时刷新（2 秒一刷会整页重建，滚着就出残影）：只在回到前台时读一次最新状态，
    // 切页和每次操作后也会即时刷新。
    @Override
    protected void onResume() {
        super.onResume();
        // J9-P2-2：AddServiceActivity 的重启线程已完成（成功或失败）：
        // 清掉信号，立即刷一次到最终态——慢于 8 秒的重启不再只靠延时刷新。
        if (restartCompletedAt != 0) {
            restartCompletedAt = 0;
            if (client != null) serviceStatus.refreshReport(false);
        }
        // A8-P1-2：从 AddServiceActivity 点“立即重启”回来时，重启还在
        // 后台跑；先立即刷一次（旧状态），再 8 秒后补刷一次，重启完成
        // 后的新状态才能显示出来。restartPending 用完即清。
        if (prefs().getBoolean("restart_pending", false)) {
            prefs().edit().remove("restart_pending").apply();
            if (client != null) serviceStatus.refreshReport(false);
            uiHandler.postDelayed(() -> serviceStatus.refreshReport(false), 8000);
        } else if (client != null) {
            serviceStatus.refreshReport(false);
        } else if (daemonWanted && !bootstrapping) {
            // A8-P2-7：1.0.117 拿掉底栏后，Magisk 里授了 root 再回 App
            // 什么也不会发生（以前 onResume 只在 client!=null 时刷新）。
            // 回前台时没连上又想要守护进程，就静默重连一次；不恢复底栏。
            // J9-P2-11/O-4：静默重连有退避——上次静默重试 5 分钟内失败过
            // 就跳过这次，别每次回前台都跑一轮完整 ensureDaemon。
            // 显式点重试（btnStatusAction）不走这里，不受退避管。
            if (System.currentTimeMillis() - lastSilentRetryFailedAt < SILENT_RETRY_BACKOFF_MS) {
                // 退避期内：跳过这次静默重试。
            } else {
                nextSilentRetry = true;
                event.bootstrap(null, true);
            }
        }
        serviceAction.refreshNotifyHint();
    }

    @Override
    protected void onSaveInstanceState(android.os.Bundle outState) {
        super.onSaveInstanceState(outState);
        outState.putInt("serviceList.svcFilter", serviceList.svcFilter);
        outState.putInt("currentTab", currentTab);
        if (serviceList.expandedSvcId != null) outState.putString("serviceList.expandedSvcId", serviceList.expandedSvcId);
        if (serviceList.expandedTaskId != null) outState.putString("serviceList.expandedTaskId", serviceList.expandedTaskId);
        if (pendingUpdateApk != null) outState.putString("pendingUpdateApk", pendingUpdateApk.getAbsolutePath());
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, android.content.Intent data) {
        // 1.0.221：导入/导出/未知应用授权回程统一转交 ConfigTransferController，
        // 解耦时漏接线导致选完文件无反应。未处理走 super。
        if (!configTransfer.handleActivityResult(requestCode, resultCode, data)) {
            super.onActivityResult(requestCode, resultCode, data);
        }
    }

    @Override
    protected void onDestroy() {
        // 1.0.70：取消所有延时回调，Activity 销毁后不再对守护进程发命令、不重建已 detach 的视图（B5）。
        uiHandler.removeCallbacksAndMessages(null);
        event.destroy();
        serviceAction.destroy();
        serviceList.destroy();
        super.onDestroy();
    }

    void showTab(int tab) {
        currentTab = tab;
        pageHome.setVisibility(tab == 0 ? View.VISIBLE : View.GONE);
        pageServices.setVisibility(tab == 1 ? View.VISIBLE : View.GONE);
        pageTasks.setVisibility(tab == 2 ? View.VISIBLE : View.GONE);
        pageSettings.setVisibility(tab == 3 ? View.VISIBLE : View.GONE);
        // 添加服务的悬浮钮在服务页和任务页显示，主页和设置页隐藏（1.0.52 起）。
        // 1.0.99：状态条在时不把 + 钮放回来——原来切页就无条件 VISIBLE，粘住的带重试状态条
        // 会被 FAB 盖住（FAB 是 Button，默认 stateListAnimator 带 z 值，盖在 elevation 0 的条上面）。
        // 1.0.113：切页时 FAB 先显示（主页和设置页不显示），方向状态清掉，
        // 显隐统一走 updateFabVisibility()。
        fabScrollHidden = false;
        event.updateFabVisibility();
        applyTabStyles(tab);
        // 选中项的灰 pill 直接落位，不滑动。
        placeTabIndicator();
        if (tab == 1 && serviceList.servicesDirty) serviceList.renderServices();
        if (tab == 2 && serviceList.tasksDirty) serviceList.renderTasks();
        if (tab == 3) {
            settings.refreshAutostartState();
            serviceAction.refreshNotifyHint();
        } else if (client != null) {
            // 切页即刷新：没有定时轮询，看哪页就读哪页的最新状态。
            serviceStatus.refreshReport(false);
        }
    }

    /** 四个页签的选中高亮统一刷一遍。 */
    void applyTabStyles(int selected) {
        // 选中 pill 全页一致，灰底（bg_tab_selected，与布局引用同一份）；
        // 黑字（深色白字）+ 实心图标见 setTabStyle，底栏不要颜色。
        if (tabIndicator != null) {
            tabIndicator.setBackgroundResource(R.drawable.bg_tab_selected);
        }
        setTabStyle(tabHomeIcon, tabHomeLabel, selected == 0,
                R.drawable.ic_home_filled, R.drawable.ic_home);
        setTabStyle(tabServicesIcon, tabServicesLabel, selected == 1,
                R.drawable.ic_server_stack_filled, R.drawable.ic_server_stack);
        setTabStyle(tabTasksIcon, tabTasksLabel, selected == 2,
                R.drawable.ic_clock_filled, R.drawable.ic_clock);
        setTabStyle(tabSettingsIcon, tabSettingsLabel, selected == 3,
                R.drawable.ic_sliders_filled, R.drawable.ic_sliders);
    }

    LinearLayout tabViewAt(int tab) {
        return tab == 0 ? tabHome : tab == 1 ? tabServices : tab == 2 ? tabTasks : tabSettings;
    }

    /** pill 左边 x 对应的页签落点（容器内边距 6dp + 页签 left），量不到返回 -1。 */
    float tabPillX(int tab) {
        LinearLayout t = tabViewAt(tab);
        if (t == null || t.getWidth() <= 0) return -1f;
        return dp(6) + t.getLeft();
    }

    void setTabStyle(ImageView icon, TextView label, boolean selected,
                             int filledIcon, int outlineIcon) {
        // 页签本身不换背景：高亮由一块独立的灰 pill 承担。
        // 四个页签选中一律黑字（深色白字，tab_selected_text）+ 实心图标，
        // 未选中回描边图标灰色；底栏不要颜色。
        icon.setImageResource(selected ? filledIcon : outlineIcon);
        int selColor = getColor(R.color.tab_selected_text);
        label.setTextColor(selected ? selColor : getColor(R.color.text_secondary));
        icon.setColorFilter(selected ? selColor : getColor(R.color.text_muted));
    }

    /** 底栏选中项的灰 pill：按选中页签定尺寸和位置，直接落位、无动画；
     *  布局还没量出宽高时直接返回，等下一次 post 再定。 */
    void placeTabIndicator() {
        if (tabIndicator == null || navContainer == null) return;
        LinearLayout target = tabViewAt(currentTab);
        if (target == null) return;
        int w = target.getWidth();
        int h = target.getHeight();
        if (w <= 0 || h <= 0) return;
        android.view.ViewGroup.LayoutParams lp = tabIndicator.getLayoutParams();
        if (lp.width != w || lp.height != h) {
            lp.width = w;
            lp.height = h;
            tabIndicator.setLayoutParams(lp);
        }
        // 指示块是 FrameLayout 的孩子：x = 容器内边距 6dp + 页签在行内的 left，y 同理。
        float x = tabPillX(currentTab);
        if (x < 0) return;
        tabIndicator.setX(x);
        tabIndicator.setY(dp(6) + target.getTop());
    }

    /** 后台把守护进程状态推回某个值：开关显示与 daemon_wanted 偏好一起记，
     *  下次进软件先按它显示，不用等后台 su 回来才从关翻到开
     *  （和开机自启的 autostart_cached 一个做法）。
     *  renderReport 每次都会调到这里：值没变就不写 prefs。 */
    void setDaemonSwitch(boolean on) {
        if (swDaemon != null) {
            suppressDaemonSwitch = true;
            swDaemon.setChecked(on);
            suppressDaemonSwitch = false;
            // 1.0.74：后台把开关推回某个值时，拇指立即定在最终位置，
            // 不让它和用户的拨动动画叠出拖影。
            swDaemon.jumpDrawablesToCurrentState();
        }
        if (prefs().getBoolean("daemon_wanted", true) != on) {
            prefs().edit().putBoolean("daemon_wanted", on).apply();
        }
    }

    /** 只改开关显示，不写 daemon_wanted 偏好、也不动 daemonWanted 意图
     *  （J-P1-1：bootstrap 偶发失败时用，用户的“想要开”意图不能因一次
     *  su 超时/拉起超时就被翻成关；开关显示关，用户再拨开即重试）。 */
    void setDaemonSwitchDisplay(boolean on) {
        if (swDaemon == null) return;
        suppressDaemonSwitch = true;
        swDaemon.setChecked(on);
        suppressDaemonSwitch = false;
        swDaemon.jumpDrawablesToCurrentState();
    }

    /** 开机自启开关显示（状态字段 autostartOn + 开关一起改，不触发监听）。 */
    void setAutostartDisplay(boolean on) {
        autostartOn = on;
        if (swAutostart == null) return;
        suppressAutostartSwitch = true;
        swAutostart.setChecked(on);
        suppressAutostartSwitch = false;
        swAutostart.jumpDrawablesToCurrentState();
    }

    /** 1.0.138：设置页守护进程卡按 KSU 偏好列表重排——守护进程行是“图标 + 标题 + 摘要 +
     *  开关”（摘要只写“运行中”/“已退出”，点开关切换），下面是管理目录行与配置行
     *  （只显示文件名，1.0.102 起）；监督间隔的值由 renderReport 回填
     *  （setSettingsInterval）。1.0.144：“配置目录”行已合并进管理目录行
     *  （管理目录行可点改目录），这里不再回填它。空值显示“—”。 */
    void setSettingsDaemon(boolean running, String root, String config) {
        if (settingsDaemonSummary != null) {
            // J9-P2-9：告警循环死了也要看得见——摘要上直接标出来，别只在日志里。
            setTextIfChanged(settingsDaemonSummary, running
                    ? (serviceStatus.alarmDead ? "运行中 · 告警异常" : "运行中") : "已退出");
        }
        if (settingsRootValue != null) {
            // 1.0.153：管理目录行只显示文件夹名（如 Ayu-go-app），不写完整路径；
            // 完整路径仍在改目录弹窗（showDirDialog）里显示。复用 fileNameOf
            // （取最后一个 / 后面的一段），与配置行“只显示文件名”同款做法。
            setTextIfChanged(settingsRootValue, dashboard.fileNameOf(root));
        }
        if (settingsConfigValue != null) {
            // 1.0.102：配置行只显示文件名（叫什么名字就显示什么），不用显示完整路径。
            setTextIfChanged(settingsConfigValue, dashboard.fileNameOf(config));
        }
    }

    /** 设置页“监督间隔”行副文：只显示监督秒数（条件检查间隔不再在界面上出现）。 */
    void setSettingsInterval(int checkSec) {
        if (settingsIntervalValue != null) {
            setTextIfChanged(settingsIntervalValue, checkSec + " 秒");
        }
    }

    /** 1.0.139：主页“查看日志”入口。守护进程日志路径不写死——先按配置解析，
     *  再回退探查，实在没有才明确提示，不打开一个只会显示“读日志失败”的页面。
     *  根因（1.0.138）：旧版 daemonLogPath() 只认旧日志目录下那一条路；
     *  但守护进程写 daemon.log 的位置由配置决定（Go 的 managerLogDir：
     *  StorageDir+分类布局 → <StorageDir>/运行日志/管理器；StorageDir 平铺 →
     *  <StorageDir>；没设 StorageDir 但设了 LogDir → <LogDir>/开机；都没设 →
     *  <Root>/开机）。配置一换目录，写死的那条路就找不到文件，tail 退出非零，
     *  LogActivity 只剩一句含糊的“读日志失败”，用户就觉得“看不了”。点击本身
     *  是接线的（home_log_row 有监听），错的是路径解析。 */
    void openDaemonLog() {
        new Thread(() -> {
            final String path = resolveDaemonLogPath();
            UiHelper.runOnUiSafe(this, () -> {
                if (path == null) {
                    toast("守护进程日志还不存在");
                } else {
                    serviceAction.openLog("守护进程", path);
                }
            });
        }).start();
    }

    /** 按 Go 的 managerLogDir 规则算出 daemon.log 的主路径，再按分类/平铺/
     *  开机三条候选回退探查，返回第一个存在的文件，实在没有返回 null。
     *  只发一次 su（一个 for 循环探完所有候选），点一次查一次，不轮询。 */
    String resolveDaemonLogPath() {
        String root = rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir;
        // 先读配置（lastConfigPath 是最近一次报告里的 config_path），按 Go 的
        // managerLogDir 规则算主路径；读不到配置就只用 root 下的候选回退。
        String storageDir = "", storageLayout = "", logDir = "";
        String cfg = lastConfigPath == null ? "" : lastConfigPath;
        if (!cfg.isEmpty()) {
            String json = DaemonManager.runSu("cat " + DaemonManager.shellQuote(cfg), 5);
            if (json != null) {
                try {
                    org.json.JSONObject o = new org.json.JSONObject(json);
                    storageDir = o.optString("storage_dir", "");
                    storageLayout = o.optString("storage_layout", "");
                    logDir = o.optString("log_dir", "");
                } catch (Exception e) {
                    Log.w(TAG, "读配置算日志路径失败，改走候选路径", e);
                }
            }
        }
        String main;
        if ("categorized".equals(storageLayout) && !storageDir.isEmpty()) {
            main = storageDir + "/运行日志/管理器/daemon.log";
        } else if (!storageDir.isEmpty()) {
            main = storageDir + "/daemon.log";
        } else if (!logDir.isEmpty()) {
            main = logDir + "/开机/daemon.log";
        } else {
            main = root + "/开机/daemon.log";
        }
        java.util.ArrayList<String> cands = new java.util.ArrayList<>();
        cands.add(main);
        cands.add(root + "/运行日志/管理器/daemon.log");
        cands.add(root + "/daemon.log");
        cands.add(root + "/开机/daemon.log");
        // 去重（主路径可能和某个候选相同），保持顺序。
        java.util.ArrayList<String> uniq = new java.util.ArrayList<>();
        for (String p : cands) if (!uniq.contains(p)) uniq.add(p);
        StringBuilder cmd = new StringBuilder();
        for (String p : uniq) {
            if (cmd.length() > 0) cmd.append(" ");
            cmd.append(DaemonManager.shellQuote(p));
        }
        String out = DaemonManager.runSu("for p in " + cmd + "; do [ -f \"$p\" ] && { echo \"$p\"; exit 0; }; done; exit 1", 5);
        if (out == null || out.trim().isEmpty()) return null;
        return out.trim().split("\n")[0];
    }


    /** 卡片代码里的尺寸都是 dp（不同密度屏幕上看起来一样大），这里统一换算成 px。
     * setPadding / LayoutParams 吃的都是 px，直接写数字在高密度屏上会缩水。
     * 教训：1.0.35 把原来的 88px 原样换成 88dp，结果按钮变成 88dp 高的巨型黑
     * 药丸、字还折行，用户说太黑又不协调——88px 在真机上只有 30dp 出头没错，
     * 但正确的修法是按 48dp 触摸目标取，不是把 px 的数字原样当 dp。 */
    int dp(float v) {
        return Math.round(v * density);
    }

    /** 文本没变就不 setText：setText 同值也会触发 invalidate/requestLayout，
     *  每次报告刷新主页/设置页十几处文本大半没变。 */
    static void setTextIfChanged(TextView tv, CharSequence s) {
        if (tv == null) return;
        CharSequence cur = tv.getText();
        if (s == null ? cur == null : s.equals(cur == null ? null : cur.toString())) return;
        tv.setText(s);
    }

    // ---------- 开机自启 ----------

    // 把“记住的目录”写进管理目录（1.0.152：选择文件搬进 Root/运行状态/，
    // <Root>/运行状态/Ayu-go.last-dir.0.json，不再放开机二进制旁边），
    // 开机时守护进程靠它发现目录。文件须 root 所有、0600，守护进程才会认。
    // A6-P2-9：用 JSONObject 生成，天然转义控制字符——手拼 JSON 只转义
    // 了 \ 与 "，目录名里的换行会把文件写成非法 JSON，开机自启静默失效。
    boolean seedBootSelection(String root) {
        String json;
        try {
            json = new JSONObject().put("root", root).toString();
        } catch (Exception e) {
            return false;
        }
        String sel = root + "/运行状态/Ayu-go.last-dir.0.json";
        return DaemonManager.runSu("mkdir -p " + DaemonManager.shellQuote(root + "/运行状态")
                + " && printf '%s' " + DaemonManager.shellQuote(json)
                + " > " + DaemonManager.shellQuote(sel)
                + " && chmod 600 " + DaemonManager.shellQuote(sel)
                + " && test -f " + DaemonManager.shellQuote(sel) + " && echo OK", 5) != null;
    }

    boolean writeBootScript(String root) {
        return writeBootScriptStatic(this, root);
    }

    /** 写开机脚本（静态版，供 syncBootBinaryLocked 在 UpgradeReceiver 里
     *  重写旧脚本时用；实例方法只是它的委托）。 */
    static boolean writeBootScriptStatic(Context ctx, String root) {
        try {
            java.io.File tmp = new java.io.File(ctx.getCacheDir(), "ayu-go.sh");
            try (java.io.FileOutputStream fos = new java.io.FileOutputStream(tmp)) {
                fos.write(bootScriptTextStatic(root).getBytes("UTF-8"));
            }
            return DaemonManager.runSu("mkdir -p /data/adb/service.d && cp "
                    + DaemonManager.shellQuote(tmp.getAbsolutePath()) + " " + BOOT_SCRIPT
                    + " && chmod 755 " + BOOT_SCRIPT
                    + " && test -x " + BOOT_SCRIPT + " && echo OK", 10) != null;
        } catch (Exception e) {
            return false;
        }
    }

    /** 开机脚本正文（静态版，供 writeBootScriptStatic 用）。 */
    static String bootScriptTextStatic(String root) {
        // 1.0.151：开机脚本恒带 --dir（选择文件已搬进 Root，不再靠
        // 二进制旁的 last-dir 文件决定带不带 --dir；目录换了 App 会
        // 重写脚本，--dir 里的目录总是最新的）。
        return "#!/system/bin/sh\n"
                + "(\n"
                + "until [ \"$(getprop sys.boot_completed)\" = \"1\" ]; do sleep 2; done\n"
                + "sleep 10\n"
                + "BIN=" + DaemonManager.shellQuote(DaemonManager.DE_BIN) + "\n"
                + "\"$BIN\" --dir "
                + DaemonManager.shellQuote(root) + " daemon >/dev/null 2>&1\n"
                + ") >/dev/null 2>&1 &\n"
                + "exit 0\n";
    }

    // 1.0.153：工作/开机二进制是同一份 DE 文件（DaemonManager.DE_BIN），
    // 不再单独往 /tmp 拷一份开机二进制。同步只做三件事：① 开机脚本还
    // 指着旧 /tmp 二进制时重写成 DE 二进制（--dir 原样保留），重写成功
    // 后删旧二进制——UpgradeReceiver 在升级完成时也跑这里，所以用户不
    // 打开 App、直接重启时脚本已经是新的，旧二进制不会在开机时被拉起；
    // ② DE 二进制是当前版且 SHA 没变就零开销跳过；③ 否则解包内嵌二进制
    // （extractBinary 自带版本/标记门与 verifyBin），验过版本后记 SHA。
    // 1.0.129：抽成 MainActivity 与 UpgradeReceiver 共用的静态方法（以 Context
    // 为参数，用 Context 的 SharedPreferences）：升级完成（MY_PACKAGE_REPLACED）
    // 与开机（BOOT_COMPLETED）时不用打开 App 也同步。只在 refreshAutostartState
    // 的后台线程与接收器里调用；没开自启（脚本不存在）或没 root 时静默返回，
    // 什么都不做；任何异常都自己吞掉，绝不把后台线程炸掉、不阻塞 bootstrap。
    // J9-P1-2：门改成版本 + SHA256 双认——上次同步的 SHA 还在且文件内容没变
    // 才零开销跳过；被替换/损坏后 SHA 对不上就重同步（仍零 su 检出）。
    // J9-P2-4：并发同步互斥——已有同步在跑时后来者直接跳过，别两个线程
    // 同时解包/写脚本。J9-P2-10：后台同步失败只记日志，不弹 toast。
    public static void syncBootBinary(Context ctx) {
        if (!bootSyncRunning.compareAndSet(false, true)) return;
        try {
            syncBootBinaryLocked(ctx);
        } finally {
            bootSyncRunning.set(false);
        }
    }

    /** 从开机脚本内容里解析 --dir 的值（脚本由 bootScriptText 生成，
     *  --dir 后跟 shellQuote(root)，即单引号括起的路径；单引号本身
     *  在 shellQuote 里写成 '\''，这里按 shell 单引号规则反转义）。
     *  解析不到返回空串，调用方跳过重写（不猜目录——猜错了会把开机
     *  守护进程指到错误的目录）。 */
    static String parseBootScriptRoot(String script) {
        int i = script.indexOf("--dir ");
        if (i < 0) return "";
        int pos = i + 6;
        while (pos < script.length() && script.charAt(pos) == ' ') pos++;
        if (pos >= script.length() || script.charAt(pos) != '\'') return "";
        StringBuilder sb = new StringBuilder();
        pos++; // 跳过开引号
        while (pos < script.length()) {
            char c = script.charAt(pos);
            if (c == '\'') {
                // '\'' 是 shell 单引号里的转义单引号（一个 ' 字符），继续读；
                // 否则是闭引号，解析完成。
                if (pos + 3 < script.length() && script.charAt(pos + 1) == '\\'
                        && script.charAt(pos + 2) == '\'' && script.charAt(pos + 3) == '\'') {
                    sb.append('\'');
                    pos += 4;
                } else {
                    return sb.toString();
                }
            } else {
                sb.append(c);
                pos++;
            }
        }
        return ""; // 没闭合，不完整
    }

    /** 旧开机脚本的 --dir 换算成新目录：默认旧 Root（/tmp）已搬进 DE，
     *  改指 FIXED_ROOT；自定义目录原样保留（用户的明确选择）。 */
    static String mapLegacyBootRoot(String root) {
        if ("/data/local/tmp/Ayu-go-app".equals(root)) return DaemonManager.FIXED_ROOT;
        return root;
    }

    static void syncBootBinaryLocked(Context ctx) {
        try {
            String scriptOut = DaemonManager.runSu("test -x " + BOOT_SCRIPT + " && echo OK", 5);
            if (scriptOut == null || !scriptOut.contains("OK")) return;
            // 旧脚本还指着 /tmp 二进制：重写成 DE 二进制（--dir 原样保留），
            // 成功后删旧二进制；重写失败时旧二进制留着——脚本还指着它，
            // 删了下次开机就拉不起守护进程。
            String script = DaemonManager.runSu("cat " + DaemonManager.shellQuote(BOOT_SCRIPT), 5);
            if (script != null && script.contains("/data/local/tmp/Ayu-go")) {
                String root = parseBootScriptRoot(script);
                if (root.isEmpty()) {
                    // --dir 解析不到：不猜目录，跳过重写（旧二进制留着，
                    // 脚本还能用；下次打开 App 时 refreshAutostartState
                    // 用已知的 rootDir 重写）。
                    Log.w(TAG, "开机脚本 --dir 解析不到，跳过重写，旧 /tmp 二进制先留着");
                } else if (writeBootScriptStatic(ctx, mapLegacyBootRoot(root))) {
                    DaemonManager.runSu("rm -f /data/local/tmp/Ayu-go", 5);
                } else {
                    Log.w(TAG, "开机脚本重写失败：仍指着旧 /tmp 二进制");
                }
            }
            SharedPreferences prefs = ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
            String syncedVersion = prefs.getString("boot_bin_synced_daemon_version", "");
            String syncedSha = prefs.getString("boot_bin_synced_sha256", "");
            if (DaemonManager.VERSION.equals(syncedVersion) && !syncedSha.isEmpty()) {
                String curSha = DaemonManager.sha256File(new java.io.File(DaemonManager.DE_BIN));
                if (syncedSha.equals(curSha)) return;
            }
            String bin = DaemonManager.extractBinary(ctx);
            if (bin == null) {
                Log.w(TAG, "开机二进制同步失败：内嵌二进制解不出来");
                return;
            }
            String verOut = DaemonManager.runSu(DaemonManager.shellQuote(bin) + " version", 5);
            if (verOut == null || !verOut.contains("Ayu-go " + DaemonManager.VERSION)) {
                Log.w(TAG, "开机二进制同步失败：解出的二进制版本不对");
                return;
            }
            recordBootBinSynced(prefs);
        } catch (Exception e) {
            // 同步只是锦上添花：静默失败，旧开机二进制继续用，不影响本次启动。
            Log.w(TAG, "开机二进制同步失败：" + e.getMessage());
        }
    }

    /** 版本验过之后才记：版本 + 当前 DE 二进制的 SHA256 一起写进 prefs。
     *  SHA 算不出来时只记版本（下次走版本验过路径补记），不记一条假 SHA。 */
    static void recordBootBinSynced(SharedPreferences prefs) {
        String sha = DaemonManager.sha256File(new java.io.File(DaemonManager.DE_BIN));
        SharedPreferences.Editor ed = prefs.edit()
                .putString("boot_bin_synced_daemon_version", DaemonManager.VERSION);
        if (sha != null) ed.putString("boot_bin_synced_sha256", sha);
        ed.apply();
    }

    Button chipButton(String text, View.OnClickListener onClick) {
        Button b = serviceAction.baseChipButton(text, R.color.brand_blue, 10, onClick);
        android.widget.LinearLayout.LayoutParams lp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT, dp(48));
        lp.setMargins(dp(6), 0, 0, 0);
        b.setLayoutParams(lp);
        return b;
    }
    void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
