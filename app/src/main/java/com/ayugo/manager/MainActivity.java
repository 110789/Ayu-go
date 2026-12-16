package com.ayugo.manager;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.os.Bundle;
import android.util.Log;
import android.view.Gravity;
import android.view.MotionEvent;
import android.view.View;
import android.widget.Button;
import android.widget.FrameLayout;
import android.widget.ImageView;
import android.widget.EditText;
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

    private static final String TAG = "Ayu-go";
    private static final String PREFS = "ayu_native";
    // 1.0.132：即时启动（stale-while-revalidate）——上次 live 报告的缓存文件
    //（App 私有目录），下次冷启动先画它，再等 live 报告来替换。
    private static final String LAST_REPORT_FILE = "last_report.json";
    /** 导入配置的文件选择器请求码（ACTION_OPEN_DOCUMENT 选 .json）。 */
    private static final int IMPORT_CONFIG_REQ = 1001;
    /** 导出配置的保存选择器请求码（ACTION_CREATE_DOCUMENT 存 .json）。 */
    private static final int EXPORT_CONFIG_REQ = 1002;
    /** 在线更新（1.0.158）：被忽略的版本号（tag，不带 v，存 SharedPreferences）。
     *  忽略后手动再查同一版只报“已是最新版本”，出现更新的版再提示。 */
    private static final String IGNORED_UPDATE_KEY = "ignored_update_version";
    /** 在线更新：系统“安装未知应用”设置页的请求码；回来后若已允许就继续安装。 */
    private static final int UNKNOWN_APP_SOURCES_REQ = 1003;
    /** 在线更新：下载中的 APK 文件名（App 缓存目录，装完即删）。 */
    private static final String UPDATE_APK_NAME = "Ayu-go-update.apk";
    // 1.0.153：工作/开机二进制是同一份 DE 文件（DaemonManager.DE_BIN），
    // BOOT_BIN（/data/local/tmp/Ayu-go）已废弃，不再单独同步一份。
    private static final String BOOT_SCRIPT = "/data/adb/service.d/ayu-go.sh";
    // J9-P2-2：AddServiceActivity 的重启线程完成时置位（成功或失败都置，
    // 值为完成时的时间戳）；onResume 收到就清掉并刷新到最终态。8 秒延时
    // 刷新仍保留作兜底。
    public static volatile long restartCompletedAt = 0;
    // J9-P2-4：开机二进制同步互斥（MainActivity 与 UpgradeReceiver 共用静态
    // 方法，锁也共用）：已有同步在跑时后来者直接跳过，别两个线程同时解包/写脚本。
    private static final java.util.concurrent.atomic.AtomicBoolean bootSyncRunning =
            new java.util.concurrent.atomic.AtomicBoolean(false);

    private volatile DaemonClient client;
    /** 在线更新（1.0.158）：等用户去开“安装未知应用”时暂存的已下载 APK，回来后继续安装。 */
    private java.io.File pendingUpdateApk;
    private volatile String rootDir = "";
    private volatile String lastConfigPath = "";
    private Models.Report report;
    // 当前 report 是不是冷启动的缓存报告（live 还没到）：缓存态主页异常卡的
    // 重启按钮禁用，别拿旧状态发命令；live 报告一到 applyReport 清掉。
    private boolean reportFromCache = false;
    private int currentTab; // 1.0.138：0 主页 1 服务 2 任务 3 设置（默认 0）
    private int svcFilter = 1; // 0 全部 1 仅运行中 2 仅已停止（1.0.74 起默认只显示运行中的）

    private TextView statusText;
    private TextView ksuStatusTitle, ksuStatusSub;
    // 1.0.138：主页状态卡只剩版本行与 PID 行（只在守护进程在跑时显示，
    // 服务数/任务数/内存搬到下面的信息卡）；圆环是满弧 + 勾的绿环，不再按运行数画比例。
    private TextView homeStatusVersion;
    private View ksuStatusCard, homeStatusMetrics;
    private RingView homeStatusRing; // 1.0.207：状态卡右下角大对勾圆环（半出界）
    // 1.0.138：主页信息卡四行（服务/定时任务/运行时长/内存）+ 服务页筛选 pill；
    // 设置页守护进程摘要（“运行中”/“已退出”，取代旧的右上徽标）+ 管理目录/监督间隔行 + 版本脚。
    private TextView homeSvcValue, homeTaskValue, homeUptimeValue, homeMemValue;
    private TextView homeSvcTotal, homeTaskTotal;
    private TextView filterRunning, filterStopped;
    private TextView settingsDaemonSummary, settingsRootValue, settingsConfigValue;
    private TextView settingsIntervalValue;
    private LinearLayout pageHome, pageServices, pageTasks, pageSettings, statusBar;
    // 没重试按钮的提示 3 秒后自己关（1.0.54 起）：只留一个 Runnable 反复用，显示新提示先撤掉旧的定时。
    // 1.0.99：原来只关条不放回 + 钮，3 秒提示消失后 + 钮一直没了，要切页才回来；
    // 现在直接走 hideStatus()（它关条 + 按当前页放回 + 钮）。不能在这里直接写 fabAdd/currentTab，
    // 它们在类里声明在后面，字段初始化器里引用会报 illegal forward reference。
    private final Runnable hideStatusRunnable = () -> hideStatus();
    private LinearLayout servicesContainer, tasksContainer;
    private LinearLayout homeAlertContainer, homeNextContainer;
    // 1.0.138：底栏 4 页——主页(0) / 服务(1) / 定时任务(2) / 设置(3)。
    private LinearLayout tabHome, tabServices, tabTasks, tabSettings;
    private ImageView tabHomeIcon, tabServicesIcon, tabTasksIcon, tabSettingsIcon;
    private TextView tabHomeLabel, tabServicesLabel, tabTasksLabel, tabSettingsLabel;
    // 底栏选中项的灰 pill：一块独立的 pill，点按直接落到选中页签下面，
    // 不滑动、不拖动（毛玻璃底 bg_nav_container 保留）。
    private View tabIndicator;
    private FrameLayout navContainer;
    private Button btnStatusAction;
    private View fabAdd;
    // 1.0.113：FAB 显隐改回方向式（下滑隐藏、上滑显示）：下滚超过 4px 藏，
    // 上滚超过 4px 或回到顶部就显示；4px 以内算抖动，不动。
    // fabScrollHidden = 下滑后 FAB 应藏起来；最终显隐还要看页签（设置页不显示）
    // 与状态条（状态条在时不显示），见 updateFabVisibility()。
    private boolean fabScrollHidden = false;
    private boolean fabShown = true; // FAB 当前是不是显示着（动画状态，避免重复起动画）
    // 1.0.138：配置目录与监督间隔的输入框不再摆在设置页上，改成箭头行 + 弹窗；
    // 弹窗里的 EditText 是局部变量（见 showDirDialog/showIntervalDialog），这里不再留字段。
    private TextView tvNotifyHint;
    private Switch swDaemon;
    private Switch swAutostart;
    // 后台把开关推回某个值时置位，监听里看到就只同步显示、不再触发动作
    //（免得 setChecked 回调把 bootstrap/quit/setAutostart 又跑一遍）。
    private boolean suppressDaemonSwitch = false;
    private boolean suppressAutostartSwitch = false;
    // 用户对守护进程的意图（设置页开关的真实状态）：开=true、关=false。
    // bootstrap 进行中用户拨了关，成功回调看到它就不会再把开关推回开，
    // 而是把刚连上的守护进程直接退出。默认 true：启动时就要拉起守护进程。
    // volatile：quit 线程发命令前要紧贴着重读它（J9-P2-1），不能读到旧值。
    private volatile boolean daemonWanted = true;
    // 开机自启当前显示状态（与 swAutostart 同步）：先按 autostart_cached 显示，
    // refreshAutostartState 后台核对后再纠正。
    private boolean autostartOn = false;
    private boolean autostartBusy = false;
    private volatile boolean bootstrapping = false;
    // A7-P2-13：排队中的 bootstrap（in-flight 的 bootstrap 完成后用它再跑一次，
    // 免得 doSaveDir 末尾的 bootstrap(dir) 被 bootstrapping==true 静默吞掉）。
    // pendingBootstrapRoot 为 null 表示“用存下的目录”；新请求到来时覆盖旧的排队项，
    // 但 A8-P2-10 例外：空目录的排队请求不能覆盖已排队的显式目录请求。
    private volatile boolean pendingBootstrap = false;
    private volatile String pendingBootstrapRoot = null;
    private volatile boolean pendingBootstrapQuiet = false;
    // J9-P2-11/O-4：排队的 bootstrap 是不是 onResume 的静默重试——在途尝试
    // 已失败时，静默重试的排队项直接丢掉，不背靠背再跑一轮；显式请求照常跑。
    private volatile boolean pendingBootstrapSilentRetry = false;
    // J9-P2-11/O-4：下一次 bootstrap() 是不是 onResume 的静默重试（调用方
    // 在调 bootstrap 之前置位，bootstrap 入口处取走）。
    private volatile boolean nextSilentRetry = false;
    // J9-P2-11/O-4：上次静默重试失败的时间（毫秒）；5 分钟内失败过，
    // onResume 就跳过这次静默重连。显式点重试不受它管。
    private volatile long lastSilentRetryFailedAt = 0;
    private static final long SILENT_RETRY_BACKOFF_MS = 5 * 60 * 1000;
    // J9-P2-9：最近一次报告里的 alarm_dead（守护进程告警循环已死）。
    private boolean alarmDead = false;
    private volatile boolean refreshRunning = false;
    private int refreshFailCount = 0; // J-P1-10：连续刷新失败计数
    // 1.0.139：守护进程启动时刻（elapsedRealtime 轴毫秒），按 PID 缓存。
    // 运行时长按它算，不再用开机时长减 60 秒估。-1 = 还没读到。
    private volatile long daemonStartElapsedMs = -1;
    private volatile int daemonStartPid = -1;
    private volatile boolean daemonStartReading = false; // 正在后台读 /proc，防重复发 su
    private volatile long daemonStartRetryAtMs = 0; // 读失败后最早可重试的时刻（防 su 风暴）
    // 1.0.66：当前展开操作按钮的服务 id（同一时间只展开一张卡）；null = 全部收起。
    // renderServices() 每次刷新重建视图，展开状态靠这个字段留住，不随刷新丢掉。
    private String expandedSvcId = null;
    // 1.0.137：当前展开操作按钮的任务 id（和服务卡的 expandedSvcId 一样，同一时间只展开一张卡）；null = 全部收起。
    // renderTasks() 每次刷新重建视图，展开状态靠这个字段留住，不随刷新丢掉。
    private String expandedTaskId = null;
    // 1.0.131：服务卡片长按拖拽排序。列表是 ScrollView + LinearLayout，
    // 没有 RecyclerView/ItemTouchHelper，拖拽全手写：图标上的长按接管手势，
    // 卡片跟手指走、别的卡片平移让出落点，松手后把全量顺序发给守护进程。
    private android.widget.ScrollView mainScroll;
    private boolean svcDragging = false; // 正在拖某一行
    private int dragPointerId = -1; // 主指针 id：多指时只有它能驱动待长按/拖拽
    private long suppressSvcClickUntilMs = 0; // 主指针先抬后剩余手指的点击抑制窗
    private boolean dragPending = false; // 手指按在图标上、还在等长按超时
    private LinearLayout dragCard = null; // 正在拖的卡片（servicesContainer 的孩子）
    private LinearLayout dragSec = null; // 正在拖的卡片里的 sec（清 pressed 状态用）
    private java.util.ArrayList<android.view.View> dragCards = null; // 拖起时的可见卡片（按显示顺序）
    private java.util.ArrayList<String> dragVisibleIds = null; // 与 dragCards 对应的服务 id
    private int dragFromIndex = -1; // 拖起时的位置
    private int dragTargetIndex = -1; // 当前手指位置对应的落点
    private float dragDownRawX = 0f; // 按下时手指的 rawX（算 touch slop 用）
    private float dragDownRawY = 0f; // 按下时手指的 rawY
    private float dragLastRawY = 0f; // 待长按期间最后一次 MOVE 的 rawY（长按那一刻当起点，卡片不跳）
    private float dragStartTransY = 0f; // 拖起时卡片已有的 translationY（正常是 0）
    private LinearLayout dragPendingCard = null; // 待长按的卡片
    private LinearLayout dragPendingSec = null; // 待长按的卡片里的 sec
    private String dragPendingId = null; // 待长按的服务 id
    private final Runnable dragLongPressRunnable = () -> {
        if (!dragPending || dragPendingCard == null) return;
        startSvcDrag();
    };
    // 1.0.69：主线程 Handler（点图标启停延时发命令用；不能用图标自己的 postDelayed，
    // 列表重建时图标会被 detach、回调会被取消，命令就永远发不出去了）。
    private final android.os.Handler uiHandler = new android.os.Handler(android.os.Looper.getMainLooper());
    // 1.0.70：刷新被 refreshRunning 挡掉时记一笔，等本轮回来再补刷一次（B9）。
    private boolean pendingRefresh = false;
    // 密度构造后取一次缓存（dp() 在建卡时被调几百次，不再每次查 DisplayMetrics）；
    // 深浅/密度变化都会重建 Activity，缓存不会过期。
    private float density = 1f;
    private int touchSlop = 0;
    private final int[] locTmp = new int[2];
    private final int[] scrollLocTmp = new int[2];
    // 服务/任务列表只在所在页可见时重建：不在该页时只记脏，
    // 切过去再建（原来每次刷新两张列表全重建，哪怕用户在主页）。
    private boolean servicesDirty = true;
    private boolean tasksDirty = true;
    // 上次存进 last_report.json 的内容：没变就不重写文件。
    private String lastSavedReportJson = null;
    // 正在执行的命令（cmd+args）：防连点重复发 restart/task.run 等。
    private final java.util.Set<String> cmdsInFlight =
            java.util.Collections.synchronizedSet(new java.util.HashSet<>());
    // 点图标启停的 300ms 延时命令（key = svc:<id> / task:<id>）：延时内再点
    // 同一图标就取消这一笔，不发命令。按 id 存，列表重建换了图标视图也认得。
    private final java.util.HashMap<String, Runnable> pendingIconToggles =
            new java.util.HashMap<>();
    // 开机自启状态检查节流：进设置页/bootstrap 成功都会触发，
    // 原来每次都跑 su + 同步门哈希；15 秒内查过就跳过，检查中不重入。
    private volatile boolean autostartCheckRunning = false;
    private volatile long lastAutostartCheckMs = 0;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        // 1.0.70：主题切换会重建 Activity，恢复筛选与展开状态（B8）。
        if (savedInstanceState != null) {
            svcFilter = savedInstanceState.getInt("svcFilter", 1);
            // 1.0.114：两格是严格二态开关，没有“全部”态；越界值钳回 1。
            if (svcFilter != 1 && svcFilter != 2) svcFilter = 1;
            expandedSvcId = savedInstanceState.getString("expandedSvcId");
            expandedTaskId = savedInstanceState.getString("expandedTaskId");
            currentTab = savedInstanceState.getInt("currentTab", 0);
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
                    onMainScroll(scrollY, oldScrollY));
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
            svcFilter = 1;
            setSvcFilterPills();
            renderServices();
        });
        filterStopped.setOnClickListener(v -> {
            svcFilter = 2;
            setSvcFilterPills();
            renderServices();
        });
        setSvcFilterPills();
        btnStatusAction.setOnClickListener(v -> bootstrap());
        // 设置页行：管理目录（1.0.144 起可点改目录，原“配置目录”行已合并进来）/
        // 监督间隔改成弹窗（Miuix 的做法），重新加载配置直接跑 reload。
        // 三行新功能（1.0.144）：日志自动清理 / 检查更新 / 配置导出与导入（1.0.156 起备份已移除）。
        findViewById(R.id.settings_root_row).setOnClickListener(v -> showDirDialog());
        findViewById(R.id.settings_interval_row).setOnClickListener(v -> showIntervalDialog());
        findViewById(R.id.settings_reload_row).setOnClickListener(v -> runCmd("reload"));
        findViewById(R.id.settings_log_cleanup_row).setOnClickListener(v -> showLogCleanupDialog());
        findViewById(R.id.settings_check_update_row).setOnClickListener(v -> showCheckUpdateDialog());
        findViewById(R.id.settings_backup_row).setOnClickListener(v -> showExportImportDialog());
        // 1.0.162：矩形按压晕开（fg_press_tint）已删——真机上按下去会出灰色正方形。
        // 行/页签/筛选 pill 不再盖按压层；卡片与小按钮的圆角版晕开（与元素同弧度）
        // 在 renderServices/renderTasks/smallButton 里另行挂。
        // root 方式发通知要走这个包的通知权限（Android 13+）：没开就弹一次系统授权，
        // 拒绝了也不再追问，守护进程发通知失败只记日志。
        requestNotificationPermission();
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
            if (checked) bootstrap(null, true); else quitDaemon();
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
            setAutostart(checked);
        });
        // 开机自启开关先按上次记住的状态显示，免得每次进设置页都先关后开闪一下；
        // 真实状态仍由后台的 refreshAutostartState() 核对后纠正。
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
        if (report == null) renderHomeExtras(null);
        if (daemonWanted) {
            // 1.0.132：即时启动（stale-while-revalidate）——先画上次存下的报告缓存，
            // 再静默 bootstrap；live 报告一到就替换缓存内容。没缓存/缓存坏了时
            // renderLastReport 返回 false，照旧走不静默的 bootstrap（显示“正在连接守护进程…”）。
            boolean cached = renderLastReport();
            bootstrap(null, cached);
        } else {
            // 守护进程留在关：不拉守护进程，直接显示“已退出”，别白白走一轮 su 拉起 + quit。
            String dir = rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir;
            setKsuStatus(2, "守护进程已退出");
            setSettingsDaemon(false, dir, "");
            showStatus("守护进程已退出，打开设置页的守护进程开关可以重新拉起。", false);
        }
    }

    private SharedPreferences prefs() {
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
            if (client != null) refreshReport(false);
        }
        // A8-P1-2：从 AddServiceActivity 点“立即重启”回来时，重启还在
        // 后台跑；先立即刷一次（旧状态），再 8 秒后补刷一次，重启完成
        // 后的新状态才能显示出来。restartPending 用完即清。
        if (prefs().getBoolean("restart_pending", false)) {
            prefs().edit().remove("restart_pending").apply();
            if (client != null) refreshReport(false);
            uiHandler.postDelayed(() -> refreshReport(false), 8000);
        } else if (client != null) {
            refreshReport(false);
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
                bootstrap(null, true);
            }
        }
        refreshNotifyHint();
    }

    @Override
    protected void onSaveInstanceState(android.os.Bundle outState) {
        super.onSaveInstanceState(outState);
        outState.putInt("svcFilter", svcFilter);
        outState.putInt("currentTab", currentTab);
        if (expandedSvcId != null) outState.putString("expandedSvcId", expandedSvcId);
        if (expandedTaskId != null) outState.putString("expandedTaskId", expandedTaskId);
    }

    @Override
    protected void onDestroy() {
        // 1.0.70：取消所有延时回调，Activity 销毁后不再对守护进程发命令、不重建已 detach 的视图（B5）。
        uiHandler.removeCallbacksAndMessages(null);
        if (statusBar != null) statusBar.removeCallbacks(hideStatusRunnable);
        if (fabAdd != null) fabAdd.animate().cancel(); // 1.0.101：FAB 滑入滑出动画别带到销毁后
        super.onDestroy();
    }

    private void showTab(int tab) {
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
        updateFabVisibility();
        applyTabStyles(tab);
        // 选中项的灰 pill 直接落位，不滑动。
        placeTabIndicator();
        if (tab == 1 && servicesDirty) renderServices();
        if (tab == 2 && tasksDirty) renderTasks();
        if (tab == 3) {
            refreshAutostartState();
            refreshNotifyHint();
        } else if (client != null) {
            // 切页即刷新：没有定时轮询，看哪页就读哪页的最新状态。
            refreshReport(false);
        }
    }

    /** 四个页签的选中高亮统一刷一遍。 */
    private void applyTabStyles(int selected) {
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

    private LinearLayout tabViewAt(int tab) {
        return tab == 0 ? tabHome : tab == 1 ? tabServices : tab == 2 ? tabTasks : tabSettings;
    }

    /** pill 左边 x 对应的页签落点（容器内边距 6dp + 页签 left），量不到返回 -1。 */
    private float tabPillX(int tab) {
        LinearLayout t = tabViewAt(tab);
        if (t == null || t.getWidth() <= 0) return -1f;
        return dp(6) + t.getLeft();
    }

    private void setTabStyle(ImageView icon, TextView label, boolean selected,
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
    private void placeTabIndicator() {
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

    /** 状态卡标题直接写状态（参考 2.0.x 的 A 布局），不再用徽章；
     *  1.0.138：主页是 KSU 式绿状态卡——在跑时标题“守护已就绪”、版本行 + PID 行
     *  显示、右下角绿环满弧 + 勾（RingView 绿模式）；没在跑时只显示一行纯文字副标题，
     *  卡片换成灰玻璃（bg_status_card_off），环和版本/PID 行隐藏。
     *  副标题 sub 只在没在跑时用（连接中 / 没起来 / 已退出）。 */
    private void setKsuStatus(int state, String sub) {
        if (ksuStatusTitle == null) return;
        ksuStatusTitle.setText(state == 1 ? "守护运行中"
                : state == 0 ? "正在连接守护进程" : "守护进程未运行");
        ksuStatusSub.setText(sub);
        // 1.0.138：副标题只在没在跑时显示；在跑时显示版本行 + PID 行。
        if (ksuStatusSub != null) ksuStatusSub.setVisibility(state == 1 ? View.GONE : View.VISIBLE);
        if (homeStatusVersion != null) homeStatusVersion.setVisibility(state == 1 ? View.VISIBLE : View.GONE);
        if (homeStatusMetrics != null) homeStatusMetrics.setVisibility(state == 1 ? View.VISIBLE : View.GONE);
        if (homeStatusRing != null) homeStatusRing.setVisibility(state == 1 ? View.VISIBLE : View.GONE);
        // 在跑：卡片磨砂绿；没在跑：卡片灰玻璃，一眼就是“没在跑”。
        if (ksuStatusCard != null) {
            ksuStatusCard.setBackgroundResource(state == 1
                    ? R.drawable.bg_status_card_green : R.drawable.bg_status_card_off);
        }
    }

    /** 日志自动清理弹窗的状态 pill（B 样式）：已开启绿底绿字、已关闭灰底灰字，点行切换。
     *  设置页守护进程/开机自启已改回开关控件，不再用这个。 */
    private void updatePill(TextView pill, boolean on) {
        if (pill == null) return;
        pill.setText(on ? "已开启" : "已关闭");
        pill.setBackgroundResource(on ? R.drawable.bg_pill_on : R.drawable.bg_pill_off);
        pill.setTextColor(getColor(on ? R.color.svc_tint_green : R.color.text_secondary));
    }

    /** 后台把守护进程状态推回某个值：开关显示与 daemon_wanted 偏好一起记，
     *  下次进软件先按它显示，不用等后台 su 回来才从关翻到开
     *  （和开机自启的 autostart_cached 一个做法）。
     *  renderReport 每次都会调到这里：值没变就不写 prefs。 */
    private void setDaemonSwitch(boolean on) {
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
    private void setDaemonSwitchDisplay(boolean on) {
        if (swDaemon == null) return;
        suppressDaemonSwitch = true;
        swDaemon.setChecked(on);
        suppressDaemonSwitch = false;
        swDaemon.jumpDrawablesToCurrentState();
    }

    /** 开机自启开关显示（状态字段 autostartOn + 开关一起改，不触发监听）。 */
    private void setAutostartDisplay(boolean on) {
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
    private void setSettingsDaemon(boolean running, String root, String config) {
        if (settingsDaemonSummary != null) {
            // J9-P2-9：告警循环死了也要看得见——摘要上直接标出来，别只在日志里。
            setTextIfChanged(settingsDaemonSummary, running
                    ? (alarmDead ? "运行中 · 告警异常" : "运行中") : "已退出");
        }
        if (settingsRootValue != null) {
            // 1.0.153：管理目录行只显示文件夹名（如 Ayu-go-app），不写完整路径；
            // 完整路径仍在改目录弹窗（showDirDialog）里显示。复用 fileNameOf
            // （取最后一个 / 后面的一段），与配置行“只显示文件名”同款做法。
            setTextIfChanged(settingsRootValue, fileNameOf(root));
        }
        if (settingsConfigValue != null) {
            // 1.0.102：配置行只显示文件名（叫什么名字就显示什么），不用显示完整路径。
            setTextIfChanged(settingsConfigValue, fileNameOf(config));
        }
    }

    /** 设置页“监督间隔”行副文：只显示监督秒数（条件检查间隔不再在界面上出现）。 */
    private void setSettingsInterval(int checkSec) {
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
    private void openDaemonLog() {
        new Thread(() -> {
            final String path = resolveDaemonLogPath();
            UiHelper.runOnUiSafe(this, () -> {
                if (path == null) {
                    toast("守护进程日志还不存在");
                } else {
                    openLog("守护进程", path);
                }
            });
        }).start();
    }

    /** 按 Go 的 managerLogDir 规则算出 daemon.log 的主路径，再按分类/平铺/
     *  开机三条候选回退探查，返回第一个存在的文件，实在没有返回 null。
     *  只发一次 su（一个 for 循环探完所有候选），点一次查一次，不轮询。 */
    private String resolveDaemonLogPath() {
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

    /** 服务页筛选小 pill 的选中态（1.0.138）：选中是蓝底白字，未选中是灰底灰字。 */
    private void setSvcFilterPills() {
        if (filterRunning == null || filterStopped == null) return;
        boolean running = svcFilter == 1;
        filterRunning.setBackgroundResource(running
                ? R.drawable.bg_filter_selected : R.drawable.bg_pill);
        filterRunning.setTextColor(getColor(running
                ? R.color.tab_selected_text : R.color.text_secondary));
        filterRunning.setTypeface(null, running ? android.graphics.Typeface.BOLD
                : android.graphics.Typeface.NORMAL);
        filterStopped.setBackgroundResource(!running
                ? R.drawable.bg_filter_selected : R.drawable.bg_pill);
        filterStopped.setTextColor(getColor(!running
                ? R.color.tab_selected_text : R.color.text_secondary));
        filterStopped.setTypeface(null, !running ? android.graphics.Typeface.BOLD
                : android.graphics.Typeface.NORMAL);
    }

    /** 1.0.139：主页“运行时长”行。按守护进程进程的真实启动时间算，精确到秒。
     *  数据来源：/proc/<守护进程PID>/stat 的 starttime 字段（开机后的时钟滴答，
     *  CLK_TCK=100），启动时刻 = starttime*10 毫秒（elapsedRealtime 轴）。
     *  App 进程看不到 root 进程的 /proc（hidepid），所以用 su 读；只在 PID
     *  变化时读一次，读到后缓存（pid → 启动时刻，持久化到偏好），之后直接用
     *  缓存算，不再发 su。手动重启守护进程 → PID 变了 → 重新读 → 从 0 计。
     *  没读到时先显示“—”，读到后自动纠正；守护进程没在跑（pid<=0）时显示“—”。
     *  读失败时 30 秒内不再重试（防 su 风暴），下次报告来时再试。 */
    private void updateHomeUptime(int pid) {
        if (homeUptimeValue == null) return;
        if (pid <= 0) {
            homeUptimeValue.setText("—");
            return;
        }
        if (daemonStartPid == pid && daemonStartElapsedMs >= 0) {
            long sec = (android.os.SystemClock.elapsedRealtime() - daemonStartElapsedMs) / 1000;
            if (sec < 0) sec = 0;
            homeUptimeValue.setText(Models.fmtUptime(sec).replace("已运行 ", ""));
            return;
        }
        homeUptimeValue.setText("—");
        if (daemonStartReading) return;
        if (android.os.SystemClock.elapsedRealtime() < daemonStartRetryAtMs) return;
        daemonStartReading = true;
        final int wantPid = pid;
        new Thread(() -> {
            long startMs = readDaemonStartMs(wantPid);
            UiHelper.runOnUiSafe(this, () -> {
                daemonStartReading = false;
                if (startMs >= 0) {
                    daemonStartPid = wantPid;
                    daemonStartElapsedMs = startMs;
                    prefs().edit().putInt("daemon_start_pid", wantPid)
                            .putLong("daemon_start_elapsed_ms", startMs).apply();
                } else {
                    // 读失败（无 root、进程已死、解析失败）：30 秒内不再重试。
                    daemonStartRetryAtMs = android.os.SystemClock.elapsedRealtime() + 30000;
                }
                // 读到了就纠正显示；读不到就保持“—”，下次报告来时再试（不瞎估）。
                if (report != null) updateHomeUptime(report.daemonPid);
            });
        }).start();
    }

    /** 读 /proc/<pid>/stat 的 starttime（开机后的时钟滴答，CLK_TCK=100），
     *  换算成 elapsedRealtime 轴的启动时刻（毫秒）。comm 不是 "Ayu-go"（PID
     *  被别的进程复用了）或读不到/解析失败时返回 -1。
     *  算式：启动时刻 = starttime * 1000 / 100 = starttime * 10（毫秒）；
     *  运行时长 = elapsedRealtime() - 启动时刻。 */
    private static long readDaemonStartMs(int pid) {
        String stat = DaemonManager.runSu("cat /proc/" + pid + "/stat", 5);
        if (stat == null) return -1;
        int open = stat.indexOf('(');
        int close = stat.lastIndexOf(')');
        if (open < 0 || close <= open) return -1;
        String comm = stat.substring(open + 1, close);
        if (!comm.contains("Ayu-go")) return -1; // PID 复用：不是守护进程
        // ')' 之后是 stat 第 3 个字段起，第 22 字段 starttime 是其后第 20 个。
        String[] f = stat.substring(close + 1).trim().split("\\s+");
        if (f.length < 20) return -1;
        long ticks;
        try {
            ticks = Long.parseLong(f[19]);
        } catch (Exception e) {
            return -1;
        }
        if (ticks < 0) return -1;
        return ticks * 10; // CLK_TCK=100：1 滴答 = 10 毫秒
    }

    /** 1.0.102：取路径最后一个 / 后面的一段当文件名；没有 / 就原样返回；空返回“—”。 */
    private static String fileNameOf(String path) {
        if (path == null || path.isEmpty()) return "—";
        int slash = path.lastIndexOf('/');
        if (slash < 0) return path;
        String name = path.substring(slash + 1);
        return name.isEmpty() ? path : name;
    }


    private void showStatus(String text, boolean showRetry) {
        // J-P2-11：状态条与右下角 + 钮同一高度会重叠，状态条在时先把 + 钮藏起来。
        // 1.0.101：显隐统一走 updateFabVisibility()（状态条可见时它会把 FAB 藏起来）。
        statusBar.setVisibility(View.VISIBLE);
        updateFabVisibility();
        statusText.setText(text);
        btnStatusAction.setVisibility(showRetry ? View.VISIBLE : View.GONE);
        // 1.0.54：提示改居中悬浮 + 自己关——没重试按钮的纯通知飘 3 秒就关，不一直占着底部；
        // 带重试的（要 root / 守护进程起不来 / 目录切失败）一直留着，等用户点重试或状态恢复。
        statusBar.removeCallbacks(hideStatusRunnable);
        if (!showRetry) statusBar.postDelayed(hideStatusRunnable, 3000);
    }

    private void hideStatus() {
        statusBar.removeCallbacks(hideStatusRunnable);
        statusBar.setVisibility(View.GONE);
        // 1.0.113：关条后 FAB 按当前滚动方向状态放回（设置页不放回），走 updateFabVisibility()。
        updateFabVisibility();
    }

    /** 1.0.113：整页 ScrollView 的滚动回调（方向式）：下滚超过 4px 藏 FAB，
     *  上滚超过 4px 或回到顶部就显示；4px 以内算抖动，不动。
     *  设置页滚动也走这里，updateFabVisibility() 会把它藏掉。 */
    private void onMainScroll(int scrollY, int oldScrollY) {
        // 1.0.131：拖拽中程序触发的 auto-scroll 不动 FAB（方向状态也不改）。
        if (svcDragging) return;
        if (currentTab == 0 || currentTab == 3) {
            // 1.0.138：主页和设置页本来就不显示 FAB，滚动回调里直接跳过。
            updateFabVisibility();
            return;
        }
        int dy = scrollY - oldScrollY;
        if (dy > 4) {
            fabScrollHidden = true;
        } else if (dy < -4 || scrollY == 0) {
            fabScrollHidden = false;
        } else {
            return; // 死区内抖动，不动
        }
        updateFabVisibility();
    }

    /** 1.0.113：FAB 最终显隐 = 页签不是设置 × 状态条不在 × 没在下滑隐藏状态。
     *  显示用 200ms 滑入动画（translationY + alpha），每次先 cancel 上一次动画，
     *  快速滚动时动画不打架。
     *  1.0.103：隐藏直接消失，不跑动画（用户要求）；先 cancel 正在跑的动画，
     *  立即置 GONE 并把位移/透明度复位，withEndAction 那套收尾逻辑随之删掉。 */
    private void updateFabVisibility() {
        if (fabAdd == null) return;
        // 1.0.138：FAB 只在服务页（1）和任务页（2）显示，主页（0）和设置页（3）隐藏。
        boolean want = (currentTab == 1 || currentTab == 2)
                && (statusBar == null || statusBar.getVisibility() != View.VISIBLE)
                && !fabScrollHidden;
        if (want == fabShown) return;
        fabShown = want;
        fabAdd.animate().cancel();
        if (want) {
            fabAdd.setVisibility(View.VISIBLE);
            fabAdd.setTranslationY(dp(80));
            fabAdd.setAlpha(0f);
            fabAdd.animate().translationY(0f).alpha(1f).setDuration(200).start();
        } else {
            fabAdd.setVisibility(View.GONE);
            fabAdd.setTranslationY(0f);
            fabAdd.setAlpha(1f);
        }
    }

    /** 启动流程：快路径一次 su 拿状态（见 DaemonManager.ensureDaemon）；起不来时再查 root。 */
    private void bootstrap() {
        bootstrap(null, false);
    }

    /** explicitRoot 非空时直接用它拉守护进程（切换配置目录时用）；平时传 null 走存下的目录。 */
    private void bootstrap(String explicitRoot) {
        bootstrap(explicitRoot, false);
    }

    /** quiet=true 时不弹“正在连接守护进程…”：拨守护进程开关时开关本身和设置页状态已够说明，
     *  不再多弹一条浮动提示。失败的提示（带重试按钮）不受影响，照常弹。 */
    private void bootstrap(String explicitRoot, boolean quiet) {
        // J9-P2-11：取走 onResume 置的静默重试标记（只有 onResume 来的才算，
        // 拨开关的 bootstrap(null, true) 是显式操作，不参与退避/去重）。
        boolean silentRetry = nextSilentRetry;
        nextSilentRetry = false;
        // A7-P2-13：in-flight 的 bootstrap 正在跑时不再静默丢掉新请求，
        // 而是把它排队（后来者覆盖先排队的），in-flight 结束后在 finally 里再跑一次。
        if (bootstrapping) {
            // A8-P2-10：空目录请求不能覆盖已排队的显式目录请求，否则新守护
            // 进程会用旧目录启动、与开机脚本指向的新目录分叉（静默分叉）。
            if (explicitRoot == null && pendingBootstrapRoot != null) return;
            pendingBootstrap = true;
            pendingBootstrapRoot = explicitRoot;
            pendingBootstrapQuiet = quiet;
            pendingBootstrapSilentRetry = silentRetry;
            return;
        }
        bootstrapping = true;
        btnStatusAction.setEnabled(false);
        if (!quiet) showStatus("正在连接守护进程…", false);
        new Thread(() -> {
            // 单元素数组：catch 里置位、finally 的嵌套 lambda 里读——普通局部变量
            // 两处赋值后就不是 effectively final，进不了嵌套 lambda。
            final boolean[] attemptFailed = new boolean[1];
            try {
                DaemonClient c = DaemonManager.ensureDaemon(MainActivity.this, explicitRoot);
                JSONObject rep = DaemonManager.lastReport != null
                        ? DaemonManager.lastReport : c.report();
                Models.Report parsed = Models.Report.from(rep);
                // 1.0.132：live 报告到手就存一份（工作线程里写，几 KB，不拖 live 路径），
                // 下次冷启动先画它。
                saveLastReport(rep.toString());
                String migratedFrom = DaemonManager.lastMigrationFrom;
                String migrateNote = DaemonManager.lastMigrationNote;
                UiHelper.runOnUiSafe(this, () -> {
                    client = c;
                    rootDir = parsed.root;
                    prefs().edit().putString("root_dir", rootDir)
                            .putString("effective_root", parsed.root).apply();
                    applyReport(parsed);
                    // 用户在连接过程中拨了关：applyReport 里已经显示了“已退出”状态条，别盖掉它。
                    if (daemonWanted) hideStatus();
                    // 启动时就预查一次开机自启状态，进设置页时开关已经是新的，不用等 su 回来。
                    refreshAutostartState();
                    if (migratedFrom != null) {
                        toast("已把服务和任务搬到 App 自带目录，"
                                + parsed.services.size() + " 个服务、"
                                + parsed.tasks.size() + " 个任务，旧目录原文件保留");
                    } else if (!migrateNote.isEmpty()) {
                        toast(migrateNote);
                    }
                });
            } catch (Exception e) {
                attemptFailed[0] = true;
                // J9-P2-11：静默重试失败了就记下时间，下次 onResume 在 5 分钟
                // 退避期内不再重连；显式 bootstrap 的失败不记（用户点了重试就照跑）。
                if (silentRetry) lastSilentRetryFailedAt = System.currentTimeMillis();
                String msg = e.getMessage();
                // 起不来时再查一次 root：没 root 才按没 root 的口径提示，
                // 平时启动不为这个单独调一次 su。
                boolean noRoot = false;
                try { noRoot = !DaemonManager.hasRoot(); } catch (Exception ignored) {}
                if (noRoot) {
                    // root 提示只在第一次进软件时显示一次，之后不再重复提示。
                    boolean shown = prefs().getBoolean("root_prompt_shown", false);
                    if (!shown) prefs().edit().putBoolean("root_prompt_shown", true).apply();
                    final boolean firstTime = !shown;
                    UiHelper.runOnUiSafe(this, () -> {
                        setKsuStatus(2, firstTime ? "请授予本软件root权限" : "没有 root 权限");
                        setDaemonSwitchDisplay(false);
                        // 1.0.117：守护进程没起来时设置页徽标也纠成“已退出”，
                        // 别让它停在布局默认的“运行中”。
                        setSettingsDaemon(false, rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir, "");
                        if (firstTime) {
                            showStatus("请授予本软件root权限", true);
                        }
                    });
                } else {
                    UiHelper.runOnUiSafe(this, () -> {
                        setKsuStatus(2, "守护进程没起来");
                        setDaemonSwitchDisplay(false);
                        setSettingsDaemon(false, rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir, "");
                        showStatus("守护进程起不来：" + msg, true);
                    });
                }
            } finally {
                bootstrapping = false;
                // A7-P2-13：finally 在工作线程里，跑排队的 bootstrap 须回主线程
                //（bootstrap 会碰 btnStatusAction / showStatus）。
                final boolean failed = attemptFailed[0];
                UiHelper.runOnUiSafe(this, () -> {
                    btnStatusAction.setEnabled(true);
                    if (pendingBootstrap) {
                        // J9-P2-11：在途尝试已失败时，静默路径排队的重试直接丢掉，
                        // 别背靠背再跑一轮完整 ensureDaemon；显式请求照常跑。
                        if (failed && pendingBootstrapSilentRetry) {
                            pendingBootstrap = false;
                            pendingBootstrapRoot = null;
                            pendingBootstrapSilentRetry = false;
                            return;
                        }
                        pendingBootstrap = false;
                        String queuedRoot = pendingBootstrapRoot;
                        boolean queuedQuiet = pendingBootstrapQuiet;
                        pendingBootstrapRoot = null;
                        pendingBootstrapSilentRetry = false;
                        bootstrap(queuedRoot, queuedQuiet);
                    }
                });
            }
        }).start();
    }

    // ---------- 即时启动：上次报告的缓存读写（1.0.132） ----------

    /** 存一份 live 报告的原始 JSON 到 last_report.json。只在 bootstrap/refresh
     *  的工作线程里调，文件很小（几 KB）；写失败就静默丢掉——下次启动当没有缓存，
     *  live 路径不受影响。 */
    private void saveLastReport(String json) {
        if (json == null || json.isEmpty() || json.equals(lastSavedReportJson)) return;
        try {
            java.io.File f = new java.io.File(getFilesDir(), LAST_REPORT_FILE);
            java.io.File tmp = new java.io.File(getFilesDir(), LAST_REPORT_FILE + ".tmp");
            try (java.io.FileOutputStream fos = new java.io.FileOutputStream(tmp)) {
                fos.write(json.getBytes("UTF-8"));
            }
            // 先写临时文件再改名：写一半进程被杀不会留下半截缓存。
            if (tmp.renameTo(f)) lastSavedReportJson = json;
        } catch (Exception ignored) {
            // 缓存写失败不影响 live 路径。
        }
    }

    /** 冷启动时读缓存并纯 UI 渲染（不碰 client、不发 IPC）。成功返回 true，
     *  文件不存在/损坏/解析失败返回 false，调用方照旧走不静默的 bootstrap。 */
    private boolean renderLastReport() {
        try {
            java.io.File f = new java.io.File(getFilesDir(), LAST_REPORT_FILE);
            if (!f.exists() || f.length() > (4 << 20)) return false;
            String json;
            try (java.io.FileInputStream fis = new java.io.FileInputStream(f)) {
                byte[] buf = new byte[(int) f.length()];
                int read = 0;
                while (read < buf.length) {
                    int n = fis.read(buf, read, buf.length - read);
                    if (n < 0) break;
                    read += n;
                }
                json = new String(buf, 0, read, "UTF-8");
            }
            Models.Report rep = Models.Report.from(new JSONObject(json));
            applyCachedReport(rep);
            return true;
        } catch (Exception ignored) {
            // 缓存损坏/解析失败：静默忽略，走原来的连接中界面。
            return false;
        }
    }

    private void refreshReport(boolean toastOnFail) {
        DaemonClient c = client;
        if (c == null) return;
        if (refreshRunning) {
            // 上一轮还没回来，跳过这一轮，不让旧报告覆盖新界面；但记一笔，等本轮回来再补刷一次（B9）。
            pendingRefresh = true;
            return;
        }
        refreshRunning = true;
        new Thread(() -> {
            try {
                JSONObject repJson = c.report();
                Models.Report rep = Models.Report.from(repJson);
                // 1.0.132：live 报告到手就存一份（工作线程里写，几 KB，不拖 live 路径），
                // 下次冷启动先画它。
                saveLastReport(repJson.toString());
                refreshFailCount = 0;
                UiHelper.runOnUiSafe(this, () -> applyReport(rep));
            } catch (Exception e) {
                refreshFailCount++;
                if (toastOnFail) UiHelper.runOnUiSafe(this, () -> toast("刷新失败：" + e.getMessage()));
                // J-P1-10：连续两次刷不到，守护进程大概率已死，别再拿着 stale client
                // 显示旧的“运行中”；client 置空并弹出带重试的状态条（点重试走 bootstrap 重连）。
                if (refreshFailCount >= 2) {
                    refreshFailCount = 0;
                    UiHelper.runOnUiSafe(this, () -> {
                        client = null;
                        // 1.0.117：守护进程连不上时设置页徽标也纠成“已退出”。
                        setSettingsDaemon(false, rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir, lastConfigPath);
                        showStatus("守护进程连不上了，点重试可以重新连接。", true);
                    });
                }
            } finally {
                refreshRunning = false;
            }
        }).start();
    }

    /** live 报告（bootstrap / refresh 成功）入口：渲染 + 客户端相关的收尾。
     *  客户端收尾只走这里——daemon 不想要时发 quit、上一轮被挡掉的刷新补刷一次；
     *  缓存渲染走 applyCachedReport，绝不碰 client。 */
    private void applyReport(Models.Report rep) {
        reportFromCache = false; // live 报告：主页异常卡的重启按钮恢复可用
        // 用户在连接过程中就把开关拨到关了：刚连上的守护进程直接退出，开关保持关。
        // 刷新（refreshReport）也会走到这里，逻辑一样：不要无条件把开关推回开。
        // 先把 client 摘下来再渲染，quit 线程随后按它发命令（见 quitDaemonClient）。
        DaemonClient quitTarget = null;
        if (!daemonWanted && client != null) {
            quitTarget = client;
            client = null;
        }
        renderReport(rep);
        if (quitTarget != null) quitDaemonClient(quitTarget);
        // 1.0.70：上一轮刷新被挡掉过，补刷一次（B9）。
        if (pendingRefresh) {
            pendingRefresh = false;
            refreshReport(false);
        }
    }

    /** 纯 UI 渲染：pill 数字、状态卡、设置页守护进程行、服务/任务列表。
     *  不碰 client、不发任何 IPC——live 渲染（applyReport）与缓存渲染
     *  （applyCachedReport）共用这一份代码。 */
    private void renderReport(Models.Report rep) {
        report = rep;
        int running = 0;
        for (Models.Svc s : rep.services) if (s.running) running++;
        int stopped = rep.services.size() - running;
        // 1.0.138：主页信息卡——服务行、定时任务行（已启用数，1.0.135 的产品定义：
        // 数 t.enabled，文案仍是“定时任务 X 个在运行”，绝不改回只数正在执行的）、
        // 运行时长行、内存行。1.0.143：服务行副文只写运行数，未运行数改走右侧橙色药丸
        // （M>0 才显示）。renderReport 也是缓存渲染（1.0.132）的入口，改一处两边一致。
        if (homeSvcValue != null) {
            setTextIfChanged(homeSvcValue, String.valueOf(running));
        }
        if (homeSvcTotal != null) {
            setTextIfChanged(homeSvcTotal, "共 " + rep.services.size() + " 个");
        }
        int enabledTasks = 0;
        for (Models.Task t : rep.tasks) if (t.enabled) enabledTasks++;
        if (homeTaskValue != null) {
            setTextIfChanged(homeTaskValue, String.valueOf(enabledTasks));
        }
        if (homeTaskTotal != null) {
            setTextIfChanged(homeTaskTotal, "共 " + rep.tasks.size() + " 个");
        }
        // 1.0.139：运行时长按守护进程进程的真实启动时间算（见 updateHomeUptime），
        // 不再用开机时长减 60 秒估；手动重启后 PID 变了会重读，从 0 重新计。
        updateHomeUptime(rep.daemonPid);
        if (homeMemValue != null) {
            setTextIfChanged(homeMemValue, Models.fmtMem(rep.daemonMemKb));
        }
        // 1.0.138：服务页筛选 pill 带实时数量（默认运行中；严格二态，1.0.114 起）。
        setTextIfChanged(filterRunning, "运行中 " + running);
        setTextIfChanged(filterStopped, "未运行 " + stopped);
        // 监督间隔行回填（用户正在弹窗里输入时不回填，不然刚输的数字会被定时刷新重置——
        // 弹窗是局部 EditText，这里只改行上的摘要文字，弹窗里的输入框不受影响）。
        setSettingsInterval(rep.checkSec);
        lastConfigPath = rep.configPath;
        if (!daemonWanted) {
            // 用户在连接过程中就把开关拨到关了：界面显示“已退出”，开关保持关；
            // 发 quit 的收尾在 applyReport 里（quitDaemonClient），这里只做纯 UI。
            setDaemonSwitch(false);
            setKsuStatus(2, "守护进程已退出");
            setSettingsDaemon(false, rep.root, lastConfigPath);
            showStatus("守护进程已退出，打开设置页的守护进程开关可以重新拉起。", false);
        } else {
            // J9-P2-9：守护进程的 alarm_dead 健康信号——告警循环死了要看得见：
            // 每次报告都记一条日志，设置页守护进程摘要上也标出来（见 setSettingsDaemon）。
            alarmDead = rep.alarmDead;
            if (alarmDead) Log.w(TAG, "alarm_dead=true：守护进程告警循环已死，定时唤醒可能不触发");
            setKsuStatus(1, "");
            // 状态卡版本行 + PID 行（只在守护进程在跑时显示；读不到 PID 时只隐藏 PID 行）。
            if (homeStatusVersion != null) {
                // 版本显示守护进程自报的 daemon_version（真正在跑的那份），
                // 老守护进程没报时退回 App 内嵌的 VERSION。
                String daemonVer = rep.daemonVersion == null || rep.daemonVersion.isEmpty()
                        ? DaemonManager.VERSION : rep.daemonVersion;
                setTextIfChanged(homeStatusVersion, "版本 " + daemonVer
                        + (rep.daemonPid > 0 ? " · PID " + rep.daemonPid : ""));
            }
            setDaemonSwitch(true);
            setSettingsDaemon(true, rep.root, rep.configPath);
        }
        renderHomeExtras(rep);
        // 只重建当前页的列表，另一页记脏、切过去再建。
        if (currentTab == 1) renderServices(); else servicesDirty = true;
        if (currentTab == 2) renderTasks(); else tasksDirty = true;
    }

    /** applyReport 里 !daemonWanted 分支的 quit 收尾（原样抽出）：对刚连上的
     *  守护进程发 quit；quit 失败时 ping 核实一次，还活着就把开关推回开并提示重试。 */
    private void quitDaemonClient(DaemonClient c) {
        new Thread(() -> {
            // 执行前复核：用户拨关后又立刻拨回开、bootstrap 已重连时，
            // 这条旧 quit 不能杀掉刚拉起的守护进程。
            if (daemonWanted || client != null) return;
            // A8-P2-8：quit 失败不能当成已退出——ping 核实一次。
            // 还活着：开关推回开（守护进程实际还在跑）、提示重试；
            // 下次回前台时 onResume 会静默重连（A8-P2-7）。
            // 结构限制：renderReport 已同步把界面清成“已退出”，这条失败路
            // 径只能靠 toast 纠正，不能把“已退出”再无声改回去。
            boolean dead = false;
            // J9-P2-1：发 quit 紧贴着再查一次——线程启动后用户可能
            // 已拨回开、新 bootstrap 已复用同一个守护进程连上。
            if (daemonWanted || client != null) return;
            try { c.cmd("quit"); dead = true; } catch (Exception ignored) {}
            if (!dead) {
                boolean alive = false;
                try { c.ping(); alive = true; } catch (Exception ignored2) {}
                dead = !alive;
            }
            if (!dead) {
                UiHelper.runOnUiSafe(this, () -> {
                    daemonWanted = true;
                    setDaemonSwitch(true);
                    toast("退出失败，请重试");
                });
            }
        }).start();
    }

    /** 1.0.132：缓存渲染——只走纯 UI 的 renderReport，绝不碰 client、绝不发 IPC；
     *  live 报告一到，bootstrap/refresh 的 applyReport 会把它替换掉。 */
    private void applyCachedReport(Models.Report rep) {
        reportFromCache = true; // 缓存报告：异常卡只展示，重启按钮禁用
        renderReport(rep);
    }

    // ---------- 服务卡片 ----------


    /** 任务分类小标题：灰色小字。 */
    private TextView sectionLabel(String text) {
        TextView tv = new TextView(this);
        tv.setText(text);
        tv.setTextSize(14);
        tv.setTextColor(getColor(R.color.text_secondary));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.setMargins(dp(8), dp(4), 0, dp(8));
        tv.setLayoutParams(lp);
        return tv;
    }

    /** 主页下半：异常提醒卡（有几个异常显示几张）+ 接下来最近两个任务。
     *  rep 为 null（还没有报告）时给空状态，不留空白。 */
    private void renderHomeExtras(Models.Report rep) {
        if (homeAlertContainer != null) {
            homeAlertContainer.removeAllViews();
            if (rep != null) {
                for (Models.Svc s : rep.services) {
                    if (!s.gaveUp) continue;
                    LinearLayout card = new LinearLayout(this);
                    card.setOrientation(LinearLayout.HORIZONTAL);
                    card.setGravity(Gravity.CENTER_VERTICAL);
                    card.setBackgroundResource(R.drawable.bg_alert_card);
                    card.setPadding(dp(16), dp(14), dp(16), dp(14));
                    LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
                    lp.topMargin = dp(12);
                    card.setLayoutParams(lp);
                    LinearLayout texts = new LinearLayout(this);
                    texts.setOrientation(LinearLayout.VERTICAL);
                    texts.setLayoutParams(new LinearLayout.LayoutParams(0,
                            LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
                    TextView title = new TextView(this);
                    title.setText(s.name + " 需要处理");
                    title.setTextSize(16);
                    title.setTypeface(null, android.graphics.Typeface.BOLD);
                    title.setTextColor(getColor(R.color.pill_warn_text));
                    texts.addView(title);
                    TextView sub = new TextView(this);
                    sub.setText("已放弃自动重启");
                    sub.setTextSize(14);
                    sub.setTextColor(getColor(R.color.pill_warn_text));
                    texts.addView(sub);
                    card.addView(texts);
                    Button restart = smallButton("重启", v -> runCmd("restart", s.id));
                    restart.setLayoutParams(new LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.WRAP_CONTENT, dp(44)));
                    // 缓存态（live 还没连上）：异常是旧状态，只展示不给重启，
                    // 免得拿过期状态发命令；live 报告一到就恢复。
                    if (reportFromCache) {
                        restart.setEnabled(false);
                        restart.setAlpha(0.45f);
                    }
                    card.addView(restart);
                    homeAlertContainer.addView(card);
                }
            }
        }
        if (homeNextContainer != null) {
            homeNextContainer.removeAllViews();
            if (rep == null) {
                TextView empty = simpleText("暂无数据，连接守护进程后显示");
                empty.setPadding(0, dp(10), 0, dp(10));
                homeNextContainer.addView(empty);
                return;
            }
            java.util.ArrayList<String[]> next = nextTaskRows(rep);
            if (next.isEmpty()) {
                TextView empty = simpleText("暂无启用任务");
                empty.setPadding(0, dp(10), 0, dp(10));
                homeNextContainer.addView(empty);
            }
            for (String[] r : next) {
                LinearLayout row = new LinearLayout(this);
                row.setOrientation(LinearLayout.HORIZONTAL);
                row.setGravity(Gravity.CENTER_VERTICAL);
                row.setPadding(0, dp(10), 0, dp(10));
                TextView time = new TextView(this);
                time.setText(r[0]);
                time.setTextSize(17);
                time.setTypeface(null, android.graphics.Typeface.BOLD);
                time.setTextColor(getColor(R.color.text_primary));
                time.setLayoutParams(new LinearLayout.LayoutParams(dp(72),
                        LinearLayout.LayoutParams.WRAP_CONTENT));
                row.addView(time);
                LinearLayout texts = new LinearLayout(this);
                texts.setOrientation(LinearLayout.VERTICAL);
                texts.setLayoutParams(new LinearLayout.LayoutParams(0,
                        LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
                TextView name = new TextView(this);
                name.setText(r[1]);
                name.setTextSize(16);
                name.setTextColor(getColor(R.color.text_primary));
                name.setSingleLine(true);
                name.setEllipsize(android.text.TextUtils.TruncateAt.END);
                texts.addView(name);
                if (!r[2].isEmpty()) {
                    TextView day = new TextView(this);
                    day.setText(r[2]);
                    day.setTextSize(13.5f);
                    day.setTextColor(getColor(R.color.text_secondary));
                    texts.addView(day);
                }
                row.addView(texts);
                // 点行跳定时任务页。
                row.setClickable(true);
                row.setFocusable(true);
                row.setOnClickListener(v -> showTab(2));
                homeNextContainer.addView(row);
            }
        }
    }

    /** 接下来最近两个定时任务：启用的 daily/week/month/every 统一算下一次
     *  时刻、按时刻排序取前二，时间在前、名称在后、带今天/明天/后天/月日
     *  标签；不足两个用其它启用任务（事件/开机后等无时刻表的）触发文案补。 */
    private java.util.ArrayList<String[]> nextTaskRows(Models.Report rep) {
        java.util.ArrayList<Object[]> timed = new java.util.ArrayList<>();
        java.util.Calendar now = java.util.Calendar.getInstance();
        for (Models.Task task : rep.tasks) {
            if (!task.enabled || task.trigger == null) continue;
            long next = nextTaskMillis(task, now);
            if (next >= 0) timed.add(new Object[]{next, task});
        }
        timed.sort((a, b) -> Long.compare((Long) a[0], (Long) b[0]));
        java.util.ArrayList<String[]> rows = new java.util.ArrayList<>();
        java.util.HashSet<String> used = new java.util.HashSet<>();
        for (Object[] e : timed) {
            if (rows.size() >= 2) break;
            Models.Task task = (Models.Task) e[1];
            java.util.Calendar c = java.util.Calendar.getInstance();
            c.setTimeInMillis((Long) e[0]);
            rows.add(new String[]{String.format(java.util.Locale.US, "%02d:%02d",
                    c.get(java.util.Calendar.HOUR_OF_DAY),
                    c.get(java.util.Calendar.MINUTE)), task.name, dayLabel(now, c)});
            used.add(task.id);
        }
        for (Models.Task task : rep.tasks) {
            if (rows.size() >= 2) break;
            if (!task.enabled || used.contains(task.id)) continue;
            String trig = task.text == null || task.text.isEmpty() ? task.trigger : task.text;
            rows.add(new String[]{"", task.name, trig == null ? "" : trig});
        }
        return rows;
    }

    /** 日期标签：今天/明天/后天，更远写月日（如 12月20日）。 */
    private static String dayLabel(java.util.Calendar now, java.util.Calendar c) {
        java.util.Calendar a = (java.util.Calendar) now.clone();
        java.util.Calendar b = (java.util.Calendar) c.clone();
        for (java.util.Calendar x : new java.util.Calendar[]{a, b}) {
            x.set(java.util.Calendar.HOUR_OF_DAY, 0);
            x.set(java.util.Calendar.MINUTE, 0);
            x.set(java.util.Calendar.SECOND, 0);
            x.set(java.util.Calendar.MILLISECOND, 0);
        }
        long days = Math.round((b.getTimeInMillis() - a.getTimeInMillis()) / 86400000f);
        if (days <= 0) return "今天";
        if (days == 1) return "明天";
        if (days == 2) return "后天";
        return (c.get(java.util.Calendar.MONTH) + 1) + "月"
                + c.get(java.util.Calendar.DAY_OF_MONTH) + "日";
    }

    /** 任务下一次触发时刻（毫秒）；无时刻表（事件/开机后）或格式认不出返回 -1。
     *  语义对齐守护进程 spec.Next：week 的星期 1=周一…7=周日；month 当月
     *  没有这一天时兜底到月末；every 以上次运行为基线加间隔，已到期按现在算，
     *  从未跑过（拿不到创建时间）以现在为基线估算。 */
    private static long nextTaskMillis(Models.Task task, java.util.Calendar now) {
        String trig = task.trigger.trim();
        java.util.regex.Matcher m;
        m = java.util.regex.Pattern.compile("^daily@(\\d{1,2}):(\\d{2})$").matcher(trig);
        if (m.matches()) {
            int[] hm = parseHm(m.group(1), m.group(2));
            if (hm == null) return -1;
            for (int i = 0; i <= 1; i++) {
                java.util.Calendar c = dayAt(now, i, hm);
                if (c.getTimeInMillis() > now.getTimeInMillis()) return c.getTimeInMillis();
            }
            return -1;
        }
        m = java.util.regex.Pattern
                .compile("^week@([1-7](?:,[1-7])*)@(\\d{1,2}):(\\d{2})$").matcher(trig);
        if (m.matches()) {
            int[] hm = parseHm(m.group(2), m.group(3));
            if (hm == null) return -1;
            java.util.HashSet<Integer> days = new java.util.HashSet<>();
            for (String d : m.group(1).split(",")) days.add(Integer.parseInt(d));
            for (int i = 0; i <= 7; i++) {
                java.util.Calendar c = dayAt(now, i, hm);
                // Calendar:周日=1…周六=7;触发串:1=周一…7=周日。
                int iso = (c.get(java.util.Calendar.DAY_OF_WEEK) + 5) % 7 + 1;
                if (days.contains(iso) && c.getTimeInMillis() > now.getTimeInMillis()) {
                    return c.getTimeInMillis();
                }
            }
            return -1;
        }
        m = java.util.regex.Pattern
                .compile("^month@(\\d{1,2})@(\\d{1,2}):(\\d{2})$").matcher(trig);
        if (m.matches()) {
            int day = Integer.parseInt(m.group(1));
            int[] hm = parseHm(m.group(2), m.group(3));
            if (day < 1 || day > 31 || hm == null) return -1;
            for (int i = 0; i <= 13; i++) {
                java.util.Calendar c = (java.util.Calendar) now.clone();
                c.set(java.util.Calendar.DAY_OF_MONTH, 1);
                c.add(java.util.Calendar.MONTH, i);
                int last = c.getActualMaximum(java.util.Calendar.DAY_OF_MONTH);
                c.set(java.util.Calendar.DAY_OF_MONTH, Math.min(day, last));
                c.set(java.util.Calendar.HOUR_OF_DAY, hm[0]);
                c.set(java.util.Calendar.MINUTE, hm[1]);
                c.set(java.util.Calendar.SECOND, 0);
                c.set(java.util.Calendar.MILLISECOND, 0);
                if (c.getTimeInMillis() > now.getTimeInMillis()) return c.getTimeInMillis();
            }
            return -1;
        }
        m = java.util.regex.Pattern.compile("^every@(\\d+)([smhd])$").matcher(trig);
        if (m.matches()) {
            long n;
            try { n = Long.parseLong(m.group(1)); } catch (Exception e) { return -1; }
            long mult = "s".equals(m.group(2)) ? 1
                    : "m".equals(m.group(2)) ? 60
                    : "h".equals(m.group(2)) ? 3600 : 86400;
            if (n <= 0 || n > (30L * 86400) / mult) return -1;
            long intervalMs = n * mult * 1000L;
            if (intervalMs < 60000L) return -1; // 与守护进程一致:间隔至少 1 分钟
            long base = task.lastUnix > 0 ? task.lastUnix * 1000L : now.getTimeInMillis();
            if (base > now.getTimeInMillis()) base = now.getTimeInMillis(); // 时钟拨回过
            long next = base + intervalMs;
            // 已到期（守护进程马上就会跑）按现在算，排在最前面。
            return Math.max(next, now.getTimeInMillis());
        }
        return -1;
    }

    /** "HH"/"MM" 两段解析成 {时,分}，越界返回 null。 */
    private static int[] parseHm(String h, String min) {
        int hh = Integer.parseInt(h), mm = Integer.parseInt(min);
        if (hh > 23 || mm > 59) return null;
        return new int[]{hh, mm};
    }

    /** now 往后 addDays 天的 hm 时刻。 */
    private static java.util.Calendar dayAt(java.util.Calendar now, int addDays, int[] hm) {
        java.util.Calendar c = (java.util.Calendar) now.clone();
        c.add(java.util.Calendar.DAY_OF_YEAR, addDays);
        c.set(java.util.Calendar.HOUR_OF_DAY, hm[0]);
        c.set(java.util.Calendar.MINUTE, hm[1]);
        c.set(java.util.Calendar.SECOND, 0);
        c.set(java.util.Calendar.MILLISECOND, 0);
        return c;
    }

    private void renderServices() {
        renderServices(false);
    }

    private void renderServices(boolean isHeal) {
        servicesDirty = false;
        // 1.0.131：重建会销毁正在拖的卡片视图，先把拖拽/待长按状态清掉
        //（不发命令、不改顺序；界面按原顺序重建，这次拖拽就当没发生）。
        if (svcDragging || dragPending) cancelSvcDragState();
        servicesContainer.removeAllViews();
        if (report == null || report.services.isEmpty()) {
            servicesContainer.addView(simpleText("暂无服务"));
            return;
        }
        // 先筛出要显示的服务（1.0.68：改回“一服务一张卡”，用户说之前那个点一下会全部显示）。
        java.util.ArrayList<Models.Svc> list = new java.util.ArrayList<>();
        for (Models.Svc s : report.services) {
            if (svcFilter == 1 && !s.running) continue;
            if (svcFilter == 2 && s.running) continue;
            list.add(s);
        }
        int shown = list.size();
        for (Models.Svc s : list) {
            LinearLayout card = new LinearLayout(this);
            card.setOrientation(LinearLayout.VERTICAL);
            card.setBackgroundResource(R.drawable.bg_glass_card);
            card.setElevation(0f);
            // 1.0.160：卡片按压晕开（20dp 圆角版，与卡片同弧度）。
            card.setForeground(getDrawable(R.drawable.fg_press_tint_card));
            card.setPadding(dp(20), dp(14), dp(20), dp(14));
            card.setTag(s.id); // 1.0.131：拖拽时按 tag 认出可见卡片的服务 id
            card.addView(serviceSection(s));
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            lp.setMargins(0, 0, 0, dp(12));
            card.setLayoutParams(lp);
            servicesContainer.addView(card);
        }
        if (shown == 0) {
            // 1.0.114：没有取消筛选的路了，按当前格子说清楚。
            servicesContainer.addView(simpleText(svcFilter == 1 ? "没有正在运行的服务"
                    : (svcFilter == 2 ? "没有未运行的服务" : "暂无服务")));
            return;
        }
        // 1.0.70：每次渲染后下一帧就自动再画一次（post()，不是 300ms 定时）。
        // 审查结论：第一遍布局量出来的尺寸是错的，第二遍才对；300ms 定时让坏的第一帧
        // 在屏幕上停了 300ms，用户看得到、截图也抓得到；改成下一帧，坏帧只存活一帧。
        // 重画里不再套重画（isHeal=true），不会循环。
        if (!isHeal) {
            servicesContainer.post(() -> {
                if (report == null) return;
                // 已切走就不在后台重建，记脏等切回来再建。
                if (currentTab == 1) renderServices(true);
                else servicesDirty = true;
            });
        }
    }

    /** 服务条目（1.0.67 起按用户发的 v2 图）：
     *  每服务一张卡，行与行之间只靠留白分开、无分隔线；每行第一行是图标 + 名字 +
     *  守护/自启蓝标签（无展开箭头，点图标启停、点卡片展开），第二行是 PID · 内存 · 运行；
     *  已放弃重启红字常显；展开后才显示五个操作按钮。 */
    /** 服务卡名字后面的蓝标签（1.0.66，按用户发的图）：浅蓝底 + 蓝字，只在开启时显示。 */
    private TextView svcTag(String text) {
        TextView c = new TextView(this);
        c.setText(text);
        c.setTextSize(14);
        c.setTypeface(null, android.graphics.Typeface.BOLD);
        c.setTextColor(getColor(R.color.chip_on_text));
        c.setBackgroundResource(R.drawable.bg_svc_chip_blue);
        c.setPadding(dp(10), dp(4), dp(10), dp(4));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.setMargins(dp(8), 0, 0, 0);
        c.setLayoutParams(lp);
        return c;
    }

    /** 服务行最前面的图标（方向 A）：48dp 点击区里居中放 44dp 圆角图标 +
     *  右下角 13dp 状态小点（小点带一圈卡片底色的描边，和图标底分开）；
     *  停了的服务整块变灰 + 灰点。实色主色底 + 白字形（SvcIcon.tileView）；
     *  官方 logo 是淡底、不染色；图标是 "none" 时 48dp 占位里居中一个
     *  12dp 圆点，占位与有图标时同尺寸、行高不跳；"letter" 时圆角底里
     *  放服务名首字母。外层 48dp + 右边距 8dp = 原来 44+12 的占宽不变。 */
    private View svcIconView(Models.Svc s) {
        String icon = SvcIcon.resolve(s);
        // A6-P2-7：存量未知图标（手改配置、跨版本删图标后读到的旧值）
        // drawable() 返回 0，setImageResource(0) 会把图清掉、只剩一块
        // 空色块——回退到首字母分支，至少有个图案。
        if (!"none".equals(icon) && !"letter".equals(icon) && SvcIcon.drawable(icon) == 0) {
            icon = "letter";
        }
        android.widget.FrameLayout wrap = new android.widget.FrameLayout(this);
        LinearLayout.LayoutParams wp = new LinearLayout.LayoutParams(dp(48), dp(48));
        wp.setMargins(0, 0, dp(8), 0);
        wrap.setLayoutParams(wp);
        if ("none".equals(icon)) {
            View dot = new View(this);
            dot.setBackgroundResource(s.running ? R.drawable.bg_dot_green : R.drawable.bg_dot_gray);
            android.widget.FrameLayout.LayoutParams dotp =
                    new android.widget.FrameLayout.LayoutParams(dp(12), dp(12));
            dotp.gravity = Gravity.CENTER;
            dot.setLayoutParams(dotp);
            wrap.addView(dot);
            return wrap;
        }
        // 方向 A 图标块（实色底 + 白字形 / 官方 logo 淡底不染色 / letter 实色底 + 白字），
        // 再在右下角叠一个状态小点。名字空时用标识当 letter 的字。
        String letterName = (s.name == null || s.name.trim().isEmpty()) ? s.id : s.name;
        android.widget.FrameLayout tile =
                (android.widget.FrameLayout) SvcIcon.tileView(this, icon, letterName, 44, s.running);
        android.widget.FrameLayout.LayoutParams tp =
                new android.widget.FrameLayout.LayoutParams(dp(44), dp(44));
        tp.gravity = Gravity.CENTER;
        tile.setLayoutParams(tp);
        View badge = new View(this);
        android.graphics.drawable.GradientDrawable badgeBg = new android.graphics.drawable.GradientDrawable();
        badgeBg.setShape(android.graphics.drawable.GradientDrawable.OVAL);
        badgeBg.setColor(getColor(s.running ? R.color.dot_running : R.color.dot_stopped));
        badgeBg.setStroke(dp(2), getColor(R.color.glass_card_fill));
        badge.setBackground(badgeBg);
        android.widget.FrameLayout.LayoutParams bp = new android.widget.FrameLayout.LayoutParams(dp(13), dp(13));
        bp.gravity = Gravity.BOTTOM | Gravity.END;
        bp.setMargins(0, 0, -dp(2), -dp(2));
        badge.setLayoutParams(bp);
        tile.addView(badge);
        wrap.addView(tile);
        return wrap;
    }

    /** 服务卡片（1.0.68 改回 1.0.66 的一服务一张卡，点本行展开后
     *  显示分隔线 + 五个操作按钮；同一时间只展开一行。 */
    private LinearLayout serviceSection(Models.Svc s) {
        LinearLayout sec = new LinearLayout(this);
        sec.setOrientation(LinearLayout.VERTICAL);
        // 1.0.68：宽高显式写死（满宽 × 包内容），不靠默认参数，避免首次布局量错尺寸。
        sec.setLayoutParams(new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT));
        sec.setPadding(0, dp(12), 0, dp(12));
        // 点本行展开/收起操作按钮；图标和五个按钮自己会吃掉点击，不会误触展开。
        sec.setClickable(true);
        sec.setOnClickListener(v -> {
            if (android.os.SystemClock.uptimeMillis() < suppressSvcClickUntilMs) return;
            expandedSvcId = s.id.equals(expandedSvcId) ? null : s.id;
            renderServices();
        });
        // 1.0.131：长按图标拖拽排序（见 onSvcCardTouch）：触摸监听只在
        // “按下时落在图标上”才接管手势，其余一律放行，点按展开不受影响。

        // 第一行（1.0.74 起方案 A）：图标（圆角 + 右下角状态小点）+ 名字 + 守护/自启蓝标签。
        // 标签只在开启时显示（守护 = restart 崩溃守护，自启 = auto 开机自启）；不加展开箭头，点卡片本身展开。
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setLayoutParams(new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT));
        row.setGravity(Gravity.CENTER_VERTICAL);
        // 1.0.131：图标块留着引用，拖拽的命中判断要按它的屏幕位置算。
        android.view.View iconView = svcIconView(s);
        row.addView(iconView);
        iconView.setClickable(true);
        iconView.setContentDescription(s.running ? "停止服务" : "启动服务");
        // 图标可点后触摸目标就是图标本身，sec 的触摸监听收不到按下事件，
        // 长按拖拽会失效——同一套 onSvcCardTouch 也挂到图标上：普通点按
        // 全程返回 false，点按启停照常触发；长按进拖拽后返回 true 吃掉
        // MOVE/UP，松手不误触发启停、也不触发展开。
        iconView.setOnTouchListener((v, ev) -> onSvcCardTouch(sec, iconView, s.id, ev));
        iconView.setOnClickListener(v -> {
            if (android.os.SystemClock.uptimeMillis() < suppressSvcClickUntilMs) return;
            // 点左侧服务图标开启/关闭，延时 300ms 防误触，延时内再点一次
            // 就取消（postIconToggle）；点卡片其它区域展开操作，两者不重叠。
            boolean target = !s.running;
            postIconToggle("svc:" + s.id, () -> {
                if (isSvcStateNow(s.id, target)) return;
                iconView.setEnabled(false);
                runCmd(target ? "start" : "stop", () -> iconView.setEnabled(true), s.id);
            });
        });
        sec.setOnTouchListener((v, ev) -> onSvcCardTouch(sec, iconView, s.id, ev));
        TextView name = new TextView(this);
        name.setText(s.name);
        name.setTextSize(20);
        name.setTypeface(null, android.graphics.Typeface.BOLD);
        name.setTextColor(getColor(R.color.text_primary));
        // 长名字省略号收尾，别把标签挤出卡片。
        name.setSingleLine(true);
        name.setEllipsize(android.text.TextUtils.TruncateAt.END);
        name.setLayoutParams(new LinearLayout.LayoutParams(0,
                LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
        row.addView(name);
        if (s.restart) row.addView(svcTag("守护"));
        if (s.auto) row.addView(svcTag("自启"));
        // 右侧不再写“运行中/未运行”文字，运行态只看图标右下角的状态小点
        // （绿=运行中、灰=未运行，见 svcIconView；筛选 pill 的文字保留不动）。
        sec.addView(row);

        // 第二行（1.0.66，按用户确认的预览）：PID · 内存 · 运行，不显示程序路径/启动命令。
        // fmtUptime 给的是“已运行 …”，这里改成“运行 …”，和预览里的写法一致。
        StringBuilder m = new StringBuilder();
        if (s.running) {
            if (s.pid > 0) m.append("PID ").append(s.pid);
            if (s.memKb > 0) {
                if (m.length() > 0) m.append(" · ");
                m.append("内存 ").append(Models.fmtMem(s.memKb));
            }
            String up = Models.fmtUptime(s.uptime);
            if (up.startsWith("已运行 ")) up = "运行 " + up.substring(4);
            if (up.equals("刚启动")) up = "运行 刚刚"; // v2 图里的写法
            if (m.length() > 0) m.append(" · ");
            m.append(up);
        } else if (!s.waiting.isEmpty()) {
            m.append(s.waiting);
        } else if (!s.lastExit.isEmpty()) {
            m.append("上次退出：").append(s.lastExit);
        }
        if (s.running && !s.waiting.isEmpty()) {
            if (m.length() > 0) m.append(" · ");
            m.append(s.waiting);
        }
        if (s.restarts > 0 && m.length() > 0) m.append(" · 重启 ").append(s.restarts).append(" 次");
        if (m.length() > 0) {
            TextView meta = new TextView(this);
            meta.setText(m.toString());
            meta.setTextSize(13.5f);
            meta.setTextColor(getColor(R.color.text_secondary));
            LinearLayout.LayoutParams mp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            mp.setMargins(0, dp(6), 0, 0);
            meta.setLayoutParams(mp);
            sec.addView(meta);
        }

        // 守护进程放弃重启的提醒保留（红字），别因为换了卡片就丢了。
        if (s.gaveUp) {
            TextView giveUp = new TextView(this);
            giveUp.setText("已放弃重启");
            giveUp.setTextSize(13.5f);
            giveUp.setTextColor(getColor(R.color.danger));
            LinearLayout.LayoutParams gp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            gp.setMargins(0, dp(6), 0, 0);
            giveUp.setLayoutParams(gp);
            sec.addView(giveUp);
        }

        // 操作按钮（1.0.66）：默认收起，只有展开的卡片才显示，前面只留白、无分隔线（1.0.179）。
        // 点卡片切换展开；点图标启停不触发展开。收起时直接返回，已放弃重启红字仍在上面常显。
        if (expandedSvcId == null || !expandedSvcId.equals(s.id)) return sec;
        // 五个等分按钮：日志 / 调参 / 重启 / 编辑 / 删除。
        // 1.0.84 起：填了面板地址的服务多一个“UI”按钮（日志/调参/UI/
        // 重启/编辑/删除，共六个等分），点开全屏看这个二进制自带的网页面板；
        // 没填地址的还是原来五个。1.0.85 起：“UI”按钮和其他按钮同样式，不突出。
        LinearLayout btns = new LinearLayout(this);
        btns.setOrientation(LinearLayout.HORIZONTAL);
        btns.setPadding(0, dp(12), 0, 0);
        btns.addView(smallButton("日志", v -> openLog(s.name, s.logPath)));
        btns.addView(smallButton("调参", v -> openTune(s)));
        if (!PanelActivity.resolvePanelUrl(s.url, s.port).isEmpty()) {
            btns.addView(smallButton("UI", v -> openPanel(s)));
        }
        btns.addView(smallButton("重启", v -> runCmd("restart", s.id)));
        btns.addView(smallButton("编辑", v -> openEditService(s)));
        Button del = smallButton("删除", v -> confirmDeleteService(s));
        del.setTypeface(null, android.graphics.Typeface.BOLD); // 只去红字，加粗保留（和以前一样）
        btns.addView(del);
        noTrailingMargin(btns);
        sec.addView(btns);
        return sec;
    }

    // ---------- 服务卡片长按拖拽排序（1.0.131） ----------

    /** 只取消“等长按”状态（长按还没到、或手指已挪开）：拖拽还没开始，不用复位任何位移。 */
    private void cancelSvcDragPending() {
        uiHandler.removeCallbacks(dragLongPressRunnable);
        dragPending = false;
        dragPendingCard = null;
        dragPendingSec = null;
        dragPendingId = null;
        dragPointerId = -1;
    }

    /** 拖拽/待长按状态全清零（renderServices 重建视图时调：旧卡片视图马上被销毁，
     *  不用复位位移；也不发命令——顺序没提交，界面按原顺序重建）。 */
    private void cancelSvcDragState() {
        cancelSvcDragPending();
        svcDragging = false;
        dragCard = null;
        dragSec = null;
        dragCards = null;
        dragVisibleIds = null;
        dragFromIndex = -1;
        dragTargetIndex = -1;
        if (mainScroll != null) mainScroll.requestDisallowInterceptTouchEvent(false);
    }

    /** 某个指针的 raw 坐标：getRawX(int) 要 API 29，minSdk 26 不能直接用，
     *  按指针 0 的 raw 与 local 差值换算（同一事件里差值对所有指针相同）。 */
    private static float rawXOf(MotionEvent ev, int idx) {
        return ev.getX(idx) + (ev.getRawX() - ev.getX(0));
    }

    private static float rawYOf(MotionEvent ev, int idx) {
        return ev.getY(idx) + (ev.getRawY() - ev.getY(0));
    }

    /** 服务卡片的触摸入口（挂在整张卡片 sec 与图标上）。
     *  只有“按下时手指落在图标的 48dp 点击区上”才可能进入拖拽；落在框外
     *  一律返回 false，点按展开、点图标启停、ScrollView 滚动都不受影响。
     *  多指时只认主指针（按下图标的那根，dragPointerId）：其它手指的
     *  MOVE/UP 一律忽略，不挪卡、不结束拖拽、也不抢待长按；主指针抬起
     *  才取消待长按或结束拖拽。长按超时前主指针挪出 touch slop、或抬起、
     *  或被 ScrollView 抢走（ACTION_CANCEL），都取消待长按，当成普通点按；
     *  长按一到就进拖拽，此后主指针的 MOVE/UP 全吃掉（返回 true），
     *  sec 的 onClick 收不到 UP，松手不会误触发展开。 */
    private boolean onSvcCardTouch(LinearLayout sec, android.view.View iconView, String svcId,
                                   MotionEvent ev) {
        int action = ev.getActionMasked();
        if (svcDragging) {
            // 拖拽中：只有主指针能挪卡/松手结束；其它手指的事件全吃掉，
            // 别让它点开别的卡或抢走手势，也别误结束拖拽。
            switch (action) {
                case MotionEvent.ACTION_MOVE: {
                    int idx = ev.findPointerIndex(dragPointerId);
                    if (idx >= 0) onSvcDragMove(rawYOf(ev, idx));
                    break;
                }
                case MotionEvent.ACTION_UP:
                case MotionEvent.ACTION_POINTER_UP:
                    if (ev.getPointerId(ev.getActionIndex()) == dragPointerId) {
                        // 还有手指留在卡上：它松开时的点击别误触发展开/启停。
                        if (ev.getPointerCount() > 1) {
                            suppressSvcClickUntilMs =
                                    android.os.SystemClock.uptimeMillis() + 500;
                        }
                        endSvcDrag();
                    }
                    break;
                case MotionEvent.ACTION_CANCEL:
                    endSvcDrag();
                    break;
                default:
                    break;
            }
            return true;
        }
        switch (action) {
            case MotionEvent.ACTION_DOWN: {
                if (dragPending) return false; // 已有主指针在等长按，后来的手指不抢
                int[] loc = new int[2];
                iconView.getLocationOnScreen(loc);
                boolean inIcon = ev.getRawX() >= loc[0]
                        && ev.getRawX() <= loc[0] + iconView.getWidth()
                        && ev.getRawY() >= loc[1]
                        && ev.getRawY() <= loc[1] + iconView.getHeight();
                if (!inIcon) return false;
                dragPending = true;
                dragPointerId = ev.getPointerId(0);
                dragPendingCard = (LinearLayout) sec.getParent();
                dragPendingSec = sec;
                dragPendingId = svcId;
                dragDownRawX = ev.getRawX();
                dragDownRawY = ev.getRawY();
                dragLastRawY = ev.getRawY();
                uiHandler.postDelayed(dragLongPressRunnable,
                        android.view.ViewConfiguration.getLongPressTimeout());
                return false;
            }
            case MotionEvent.ACTION_MOVE: {
                if (!dragPending) return false;
                int idx = ev.findPointerIndex(dragPointerId);
                if (idx < 0) return false; // 主指针不在这批事件里，不动
                float rawX = rawXOf(ev, idx), rawY = rawYOf(ev, idx);
                dragLastRawY = rawY;
                int slop = touchSlop;
                if (Math.abs(rawX - dragDownRawX) > slop
                        || Math.abs(rawY - dragDownRawY) > slop) {
                    // 还没到长按时间就挪开了：这是滚动或点按，取消待长按。
                    cancelSvcDragPending();
                }
                return false;
            }
            case MotionEvent.ACTION_UP:
            case MotionEvent.ACTION_POINTER_UP: {
                // 只有主指针抬起才取消待长按；其它手指抬起不影响。
                if (dragPending
                        && ev.getPointerId(ev.getActionIndex()) == dragPointerId) {
                    if (ev.getPointerCount() > 1) {
                        suppressSvcClickUntilMs =
                                android.os.SystemClock.uptimeMillis() + 500;
                    }
                    cancelSvcDragPending();
                }
                return false; // 放行：UP 走 onTouchEvent，点按展开照常
            }
            case MotionEvent.ACTION_CANCEL: {
                if (dragPending) cancelSvcDragPending();
                return false;
            }
            default:
                return false;
        }
    }

    /** 长按到了：开始拖拽。 */
    private void startSvcDrag() {
        if (!dragPending || dragPendingCard == null || dragPendingId == null) return;
        // 收集当前可见卡片：servicesContainer 的孩子里带 String tag 的就是服务卡，
        // “没有正在运行的服务”那行占位文字没 tag，自然跳过。
        java.util.ArrayList<android.view.View> cards = new java.util.ArrayList<>();
        java.util.ArrayList<String> ids = new java.util.ArrayList<>();
        for (int i = 0; i < servicesContainer.getChildCount(); i++) {
            android.view.View child = servicesContainer.getChildAt(i);
            Object tag = child.getTag();
            if (tag instanceof String) {
                cards.add(child);
                ids.add((String) tag);
            }
        }
        int from = ids.indexOf(dragPendingId);
        if (from < 0 || cards.size() < 2 || !cards.contains(dragPendingCard)) {
            // 只有一张卡、或列表中途被重建：这次长按就当没发生，清掉 pending，
            // 后面的 UP 正常走点按展开。
            cancelSvcDragPending();
            return;
        }
        dragCards = cards;
        dragVisibleIds = ids;
        dragFromIndex = from;
        dragTargetIndex = from;
        dragCard = dragPendingCard;
        dragSec = dragPendingSec;
        // 长按那一刻的手指位置当起点（待长按期间手指可能轻微挪动过），卡片不跳。
        dragDownRawY = dragLastRawY;
        dragStartTransY = dragCard.getTranslationY();
        dragPending = false;
        dragPendingCard = null;
        dragPendingSec = null;
        dragPendingId = null;
        svcDragging = true;
        // 拖起来：震一下 + 抬起（translationZ + 微微放大），跟手指走；
        // ScrollView 不再拦截手势（拖拽中不滚动，滚到边沿时由下面的 auto-scroll 代劳）。
        dragCard.performHapticFeedback(android.view.HapticFeedbackConstants.LONG_PRESS);
        dragCard.setTranslationZ(dp(8));
        dragCard.setScaleX(1.03f);
        dragCard.setScaleY(1.03f);
        dragCard.requestDisallowInterceptTouchEvent(true);
        if (mainScroll != null) mainScroll.requestDisallowInterceptTouchEvent(true);
    }

    /** 拖拽中手指移动：被拖卡片跟手指走（夹在容器上下沿内），算出落点，
     *  落点变了就让别的卡片平移让出位置；拖到边沿时 ScrollView 跟着滚一段。 */
    private void onSvcDragMove(float rawY) {
        if (!svcDragging || dragCard == null || dragCards == null || dragVisibleIds == null) return;
        if (mainScroll != null) mainScroll.requestDisallowInterceptTouchEvent(true);
        float minT = -dragCard.getTop();
        float maxT = servicesContainer.getHeight() - dragCard.getTop() - dragCard.getHeight();
        float t = dragStartTransY + (rawY - dragDownRawY);
        if (t < minT) t = minT;
        if (t > maxT) t = maxT;
        dragCard.setTranslationY(t);
        // 落点：被拖卡片中心压过第几张卡的中心，就插到第几位（按布局中心算，
        // 别的卡片的 translationY 不参与，避免换位后中心来回跳）。
        float center = dragCard.getTop() + t + dragCard.getHeight() / 2f;
        int target = 0;
        for (int i = 0; i < dragCards.size(); i++) {
            android.view.View c = dragCards.get(i);
            if (c == dragCard) continue;
            float cc = c.getTop() + c.getHeight() / 2f;
            if (cc < center) target++;
        }
        if (target != dragTargetIndex) {
            dragTargetIndex = target;
            applySvcDragShifts();
        }
        autoScrollForSvcDrag();
    }

    /** 按当前落点平移别的卡片，让出要落的位置：拖下去时被越过的卡片上移一格，
     *  拖上来时被越过的卡片下移一格；一格 = 被拖卡片的高度 + 卡间距 12dp。 */
    private void applySvcDragShifts() {
        if (dragCards == null || dragCard == null) return;
        float step = dragCard.getHeight() + dp(12);
        for (int j = 0; j < dragCards.size(); j++) {
            android.view.View c = dragCards.get(j);
            if (c == dragCard) continue;
            float shift = 0f;
            if (dragFromIndex < dragTargetIndex) {
                if (j > dragFromIndex && j <= dragTargetIndex) shift = -step;
            } else if (dragFromIndex > dragTargetIndex) {
                if (j >= dragTargetIndex && j < dragFromIndex) shift = step;
            }
            c.setTranslationY(shift);
        }
    }

    /** 拖到视口上下沿 72dp 内时 ScrollView 每次滚 16dp，手指不用松开就能
     *  把卡片拖到屏幕外的行。位移按容器坐标算，滚动不影响落点计算。 */
    private void autoScrollForSvcDrag() {
        if (mainScroll == null || dragCard == null) return;
        int[] cardLoc = locTmp;
        dragCard.getLocationOnScreen(cardLoc);
        int[] scrollLoc = scrollLocTmp;
        mainScroll.getLocationOnScreen(scrollLoc);
        int edge = dp(72);
        int topEdge = scrollLoc[1] + edge;
        int bottomEdge = scrollLoc[1] + mainScroll.getHeight() - edge;
        if (cardLoc[1] < topEdge) {
            mainScroll.scrollBy(0, -dp(16));
        } else if (cardLoc[1] + dragCard.getHeight() > bottomEdge) {
            mainScroll.scrollBy(0, dp(16));
        }
    }

    /** 松手：没换位就把所有卡片弹回原位、不发命令；换位了就提交新顺序。
     *  UP 已被触摸监听吃掉，sec 的 onClick 不会触发，不用另设标志位防误触。 */
    private void endSvcDrag() {
        if (!svcDragging) return;
        svcDragging = false;
        if (mainScroll != null) mainScroll.requestDisallowInterceptTouchEvent(false);
        android.view.View card = dragCard;
        LinearLayout sec = dragSec;
        java.util.ArrayList<android.view.View> cards = dragCards;
        java.util.ArrayList<String> visibleIds = dragVisibleIds;
        int from = dragFromIndex, target = dragTargetIndex;
        dragCard = null;
        dragSec = null;
        dragCards = null;
        dragVisibleIds = null;
        dragFromIndex = -1;
        dragTargetIndex = -1;
        dragPointerId = -1;
        // UP 被触摸监听吃掉了，sec 的 onTouchEvent 没跑到，pressed 不会自己清。
        if (card != null) card.setPressed(false);
        if (sec != null) sec.setPressed(false);
        if (card == null || cards == null || visibleIds == null || target == from || target < 0) {
            if (cards != null) {
                for (android.view.View c : cards) {
                    c.animate().translationY(0f).setDuration(150).start();
                }
            }
            if (card != null) {
                card.animate().translationZ(0f).scaleX(1f).scaleY(1f).setDuration(150).start();
            }
            return;
        }
        java.util.ArrayList<String> newVisible = new java.util.ArrayList<>(visibleIds);
        String moved = newVisible.remove(from);
        newVisible.add(target, moved);
        if (!commitSvcReorder(newVisible)) {
            // 没提交（可见集对不上等）：卡片弹回原位，不发命令。
            for (android.view.View c : cards) {
                c.animate().translationY(0f).setDuration(150).start();
            }
            card.animate().translationZ(0f).scaleX(1f).scaleY(1f).setDuration(150).start();
        }
        // 提交了：commitSvcReorder 里已按新顺序重建列表（重建会清掉拖拽的位移/抬起）。
    }

    /** 把新的可见顺序映射回全量顺序、发给守护进程；成功返回 true。
     *  可见列表只是按筛选（运行中/未运行）筛出的子集：被筛掉的服务留在原来
     *  的槽位不动，可见服务按新顺序填进这些槽位；svc.hide 藏起来的服务同样
     *  留在原槽位（全量顺序走 report.allServiceIds，见下）。
     *  例：全量 [A运, B停, C运, D停]，可见运行中 [A, C]，把 C 拖到 A 上面 →
     *  可见 [C, A] → 全量 [C, B, A, D]。
     *  发之前先在界面上按新顺序重排（乐观更新），守护进程拒绝时再恢复原顺序
     *  并只弹一个 toast。 */
    private boolean commitSvcReorder(java.util.ArrayList<String> newVisible) {
        if (report == null) return false;
        // 全量 id：优先用 report.allServiceIds（守护进程配置里的完整顺序，
        // 含 svc.hide 藏起来的服务——svc.reorder 要求精确全排列，少一个都会被拒；
        // 它为空时才退回显示用的 report.services）。
        java.util.ArrayList<String> fullIds = new java.util.ArrayList<>();
        if (report.allServiceIds != null && !report.allServiceIds.isEmpty()) {
            fullIds.addAll(report.allServiceIds);
        } else {
            for (Models.Svc s : report.services) fullIds.add(s.id);
        }
        java.util.HashSet<String> visibleSet = new java.util.HashSet<>(newVisible);
        java.util.ArrayList<Integer> slots = new java.util.ArrayList<>();
        for (int i = 0; i < fullIds.size(); i++) {
            if (visibleSet.contains(fullIds.get(i))) slots.add(i);
        }
        if (slots.size() != newVisible.size()) return false; // 可见集对不上（中途刷新过），不动
        java.util.ArrayList<String> newFull = new java.util.ArrayList<>(fullIds);
        for (int k = 0; k < slots.size(); k++) newFull.set(slots.get(k), newVisible.get(k));
        if (newFull.equals(fullIds)) return false; // 映射完没变，不发命令
        // 乐观更新：按新顺序重排 report.services 并重建列表（重建会清掉拖拽的位移/抬起）。
        java.util.ArrayList<Models.Svc> prevOrder = new java.util.ArrayList<>(report.services);
        java.util.HashMap<String, Models.Svc> byId = new java.util.HashMap<>();
        for (Models.Svc s : report.services) byId.put(s.id, s);
        java.util.ArrayList<Models.Svc> reordered = new java.util.ArrayList<>();
        for (String id : newFull) {
            Models.Svc s = byId.get(id);
            if (s != null) reordered.add(s);
        }
        if (reordered.size() != prevOrder.size()) return false; // id 对不上，不动
        report.services.clear();
        report.services.addAll(reordered);
        // 全量顺序也同步乐观更新：刷新回来前再拖一次时，
        // 映射用的还是旧全量顺序会把第一次拖拽撤销掉。
        java.util.ArrayList<String> prevFullIds = new java.util.ArrayList<>(report.allServiceIds);
        report.allServiceIds.clear();
        report.allServiceIds.addAll(newFull);
        renderServices();
        // 发给守护进程：svc.reorder，data 直接是全量 id 的 JSON 字符串数组
        //（不是 {"ids": [...]} 对象：Go 侧 cmdReorderServices 按 []string 解析 data，
        // 对象会报“参数格式错误”；Data 为空时 Go 才改走 Args，App 走 Data 这条路）。
        // 注意：老守护进程没有这条命令，会回“未知命令: svc.reorder”，同样走拒绝分支恢复。
        DaemonClient c = client;
        if (c == null) {
            report.services.clear();
            report.services.addAll(prevOrder);
            report.allServiceIds.clear();
            report.allServiceIds.addAll(prevFullIds);
            renderServices();
            toast("守护进程还没连上，顺序没存上");
            return true;
        }
        final java.util.ArrayList<String> sendIds = newFull;
        final java.util.ArrayList<Models.Svc> prev = prevOrder;
        final Models.Report sentReport = report;
        new Thread(() -> {
            try {
                org.json.JSONArray ids = new org.json.JSONArray();
                for (String id : sendIds) ids.put(id);
                c.cmdDataArray("svc.reorder", ids);
                UiHelper.runOnUiSafe(this, () -> refreshReport(false));
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> {
                    // 期间已刷到新报告时别拿旧顺序盖掉新数据，只提示。
                    if (report == sentReport) {
                        report.services.clear();
                        report.services.addAll(prev);
                        report.allServiceIds.clear();
                        report.allServiceIds.addAll(prevFullIds);
                        renderServices();
                    }
                    toast("排序没存上，已恢复原顺序：" + e.getMessage());
                });
            }
        }).start();
        return true;
    }

    // ---------- 任务卡片 ----------

    private void renderTasks() {
        tasksDirty = false;
        tasksContainer.removeAllViews();
        if (report == null || report.tasks.isEmpty()) {
            tasksContainer.addView(simpleText("暂无定时任务"));
            return;
        }
        // 1.0.205：按触发类型分组（定时/开机后/事件/已停用），组内保持配置顺序。
        java.util.LinkedHashMap<String, java.util.ArrayList<Models.Task>> tgroups =
                new java.util.LinkedHashMap<>();
        for (String g : new String[]{"定时", "开机后", "事件", "已停用"}) {
            tgroups.put(g, new java.util.ArrayList<>());
        }
        for (Models.Task task : report.tasks) {
            tgroups.get(taskGroupOf(task)).add(task);
        }
        boolean first = true;
        for (java.util.Map.Entry<String, java.util.ArrayList<Models.Task>> e : tgroups.entrySet()) {
            if (e.getValue().isEmpty()) continue;
            tasksContainer.addView(sectionLabel(e.getKey()));
            first = true;
            for (Models.Task t : e.getValue()) {
            LinearLayout card = new LinearLayout(this);
            card.setOrientation(LinearLayout.VERTICAL);
            card.setBackgroundResource(R.drawable.bg_glass_card);
            card.setElevation(0f);
            // 1.0.160：卡片按压晕开（20dp 圆角版，与卡片同弧度）。
            card.setForeground(getDrawable(R.drawable.fg_press_tint_card));
            card.setPadding(dp(20), dp(8), dp(20), dp(8));
            card.addView(taskSection(t));
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            if (!first) lp.topMargin = dp(12);
            card.setLayoutParams(lp);
            tasksContainer.addView(card);
            first = false;
            }
        }
    }

    /** 任务分组：禁用归已停用；boot@ 归开机后；
     *  daily@/week@/month@/every@ 归定时（与守护进程触发写法一致）；
     *  其余事件触发归事件。 */
    private String taskGroupOf(Models.Task t) {
        if (!t.enabled) return "已停用";
        String trig = t.trigger == null ? "" : t.trigger.trim();
        if (trig.startsWith("boot@")) return "开机后";
        if (trig.startsWith("daily@") || trig.startsWith("week@")
                || trig.startsWith("month@") || trig.startsWith("every@")) return "定时";
        return "事件";
    }

    /** 任务条目（Miuix：大卡里的一行）：图标 + 名字（无开关，点左侧图标启用/禁用，
     * 启用时图标彩色+名字主色、禁用时图标变灰+名字次色）；触发信息单独一行顶满宽；
     * 按钮一行四个等分（1.0.54 起，紧凑版）：运行叫“运行”不叫“立即运行”，四个两字钮一样宽。
     * 1.0.137：默认收起，点卡片展开后显示四个操作按钮（无分隔线）（和服务卡一样，同一时间只展开一张卡）。 */
    private LinearLayout taskSection(Models.Task t) {
        LinearLayout sec = new LinearLayout(this);
        sec.setOrientation(LinearLayout.VERTICAL);
        // 1.0.137：宽高显式写死（满宽 × 包内容），和服务卡一样，点按区域盖满整张卡。
        sec.setLayoutParams(new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT));
        sec.setPadding(0, dp(12), 0, dp(12));
        // 点卡片展开/收起操作按钮；左侧图标和四个按钮自己会吃掉点击，不会误触展开。
        sec.setClickable(true);
        sec.setOnClickListener(v -> {
            // 1.0.165：回到 1.0.159 的无动画即时展开——只切换展开态、重建，按钮行立即出现/消失。
            expandedTaskId = t.id.equals(expandedTaskId) ? null : t.id;
            renderTasks();
        });

        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(Gravity.CENTER_VERTICAL);
        // 1.0.130：任务图标（方向 A，44dp 实色底 + 白字形 / 官方 logo 淡底不染色 /
        // letter 实色底 + 白首字母；""=自动按名字推断首字母；禁用的任务整块变灰）。
        // 没图标（"none"）时 tileView 返回空块，48dp 点击区里只占位，
        // 与有图标时同尺寸。点击区 48dp、图标块 44dp 居中，和服务图标一致。
        String taskIcon = SvcIcon.resolveTask(t);
        if (!"none".equals(taskIcon) && !"letter".equals(taskIcon)
                && SvcIcon.drawable(taskIcon) == 0) {
            taskIcon = "letter";
        }
        android.widget.FrameLayout icon = new android.widget.FrameLayout(this);
        icon.setLayoutParams(new LinearLayout.LayoutParams(dp(48), dp(48)));
        android.view.View tile = SvcIcon.tileView(this, taskIcon, t.name, 44, t.enabled);
        android.widget.FrameLayout.LayoutParams tp =
                new android.widget.FrameLayout.LayoutParams(dp(44), dp(44));
        tp.gravity = Gravity.CENTER;
        tile.setLayoutParams(tp);
        icon.addView(tile);
        row.addView(icon);
        icon.setClickable(true);
        icon.setContentDescription(t.enabled ? "停用任务" : "启用任务");
        icon.setOnClickListener(v -> {
            // 点左侧任务图标启用/禁用（不再用开关控件），延时 300ms 防误触、
            // 延时内再点取消，与服务图标一致；点卡片其它区域展开操作。
            boolean target = !t.enabled;
            postIconToggle("task:" + t.id, () -> {
                if (isTaskEnabledNow(t.id, target)) return;
                icon.setEnabled(false);
                runCmd(target ? "task.on" : "task.off", () -> icon.setEnabled(true), t.id);
            });
        });
        TextView name = new TextView(this);
        name.setText(t.name);
        name.setTextSize(18);
        name.setTypeface(null, android.graphics.Typeface.BOLD);
        // 禁用时名字也跟着变次色，和图标变灰一起区分启用态（无开关后靠颜色看状态）。
        name.setTextColor(getColor(t.enabled ? R.color.text_primary : R.color.text_secondary));
        name.setSingleLine(true);
        name.setEllipsize(android.text.TextUtils.TruncateAt.END);
        LinearLayout.LayoutParams np = new LinearLayout.LayoutParams(0,
                LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
        np.setMargins(dp(8), 0, dp(12), 0);
        name.setLayoutParams(np);
        row.addView(name);
        sec.addView(row);

        TextView meta = new TextView(this);
        // 1.0.167：只给“结果 rc=X”这一段上色（ForegroundColorSpan），其余文字不动。
        // rc=0 / 未跑过（"-"）保持 text_secondary；rc=2 琥珀色；其他非零红色。
        String rcStr = t.lastUnix > 0 ? String.valueOf(t.lastRc) : "-";
        String metaPrefix = "触发：" + (t.text == null || t.text.isEmpty() ? t.trigger : t.text)
                + " · 上次：" + Models.fmtTime(t.lastUnix) + " · ";
        String metaText = metaPrefix + "结果 rc=" + rcStr
                + (t.running ? " · 正在运行" : "");
        android.text.SpannableStringBuilder metaSb =
                new android.text.SpannableStringBuilder(metaText);
        if (t.lastUnix > 0 && t.lastRc != 0) {
            // 按前缀长度定位，不用 indexOf——触发文案里含“结果 rc=”时会错位。
            int rcStart = metaPrefix.length();
            int rcEnd = rcStart + "结果 rc=".length() + rcStr.length();
            metaSb.setSpan(new android.text.style.ForegroundColorSpan(getColor(
                    t.lastRc == 2 ? R.color.pill_warn_text : R.color.danger)),
                    rcStart, rcEnd, android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
        }
        meta.setText(metaSb);
        meta.setTextSize(13.5f);
        meta.setTextColor(getColor(R.color.text_secondary));
        meta.setLineSpacing(0, 1.4f);
        LinearLayout.LayoutParams mp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        mp.setMargins(dp(56), dp(8), 0, 0);
        meta.setLayoutParams(mp);
        sec.addView(meta);

        // 操作按钮（1.0.137）：默认收起，只有展开的卡片才显示，前面只留白、无分隔线（1.0.179）。
        // 点卡片切换展开；点图标启停不触发展开。收起时直接返回。
        if (expandedTaskId == null || !expandedTaskId.equals(t.id)) return sec;
        // 按钮一行四个等分（1.0.54 起，紧凑版）：运行/日志/编辑/删除。
        LinearLayout btns = new LinearLayout(this);
        btns.setOrientation(LinearLayout.HORIZONTAL);
        btns.setPadding(0, dp(12), 0, 0);
        btns.addView(smallButtonPrimary("运行", v -> runCmd("task.run", t.id)));
        btns.addView(smallButton("日志", v -> openLog(t.name, t.logPath)));
        btns.addView(smallButton("编辑", v -> openEditTask(t)));
        Button del = smallButton("删除", v -> confirmDeleteTask(t));
        del.setTypeface(null, android.graphics.Typeface.BOLD); // 只去红字，加粗保留（和以前一样）
        btns.addView(del);
        noTrailingMargin(btns);
        sec.addView(btns);
        return sec;
    }

    /** 卡片代码里的尺寸都是 dp（不同密度屏幕上看起来一样大），这里统一换算成 px。
     * setPadding / LayoutParams 吃的都是 px，直接写数字在高密度屏上会缩水。
     * 教训：1.0.35 把原来的 88px 原样换成 88dp，结果按钮变成 88dp 高的巨型黑
     * 药丸、字还折行，用户说太黑又不协调——88px 在真机上只有 30dp 出头没错，
     * 但正确的修法是按 48dp 触摸目标取，不是把 px 的数字原样当 dp。 */
    private int dp(float v) {
        return Math.round(v * density);
    }

    /** 文本没变就不 setText：setText 同值也会触发 invalidate/requestLayout，
     *  每次报告刷新主页/设置页十几处文本大半没变。 */
    private static void setTextIfChanged(TextView tv, CharSequence s) {
        if (tv == null) return;
        CharSequence cur = tv.getText();
        if (s == null ? cur == null : s.equals(cur == null ? null : cur.toString())) return;
        tv.setText(s);
    }

    /** J-P2-5：最新 report 里该服务是不是已经处在期望的运行态（是则延时命令已过时，不再发）。 */
    private boolean isSvcStateNow(String id, boolean running) {
        if (report == null) return false;
        for (Models.Svc cur : report.services) {
            if (cur.id.equals(id)) return cur.running == running;
        }
        return false;
    }

    /** J-P2-5：最新 report 里该任务是不是已经处在期望的启用态。 */
    private boolean isTaskEnabledNow(String id, boolean enabled) {
        if (report == null) return false;
        for (Models.Task cur : report.tasks) {
            if (cur.id.equals(id)) return cur.enabled == enabled;
        }
        return false;
    }

    /** 点图标启停的 300ms 延时：同一 key 已有一笔待发时，这次点击取消它
     *  （防误触的后悔路），不排新的一笔；没有待发才排，300ms 后执行 action。
     *  用 uiHandler 而不是图标自己的 postDelayed：列表重建 detach 图标时
     *  回调不会被取消（1.0.69 的教训）。 */
    private void postIconToggle(String key, Runnable action) {
        Runnable pending = pendingIconToggles.remove(key);
        if (pending != null) {
            uiHandler.removeCallbacks(pending);
            return;
        }
        Runnable[] holder = new Runnable[1];
        holder[0] = () -> {
            pendingIconToggles.remove(key, holder[0]);
            action.run();
        };
        pendingIconToggles.put(key, holder[0]);
        uiHandler.postDelayed(holder[0], 300);
    }

    // ---------- 小部件 ----------


    private TextView simpleText(String s) {
        TextView tv = new TextView(this);
        tv.setText(s);
        tv.setTextSize(14);
        tv.setTextColor(getColor(R.color.text_secondary));
        return tv;
    }

    /** 行里最后一个按钮去掉右边的 12dp 间距，不然整行右边会短一截。 */
    private void noTrailingMargin(LinearLayout row) {
        int n = row.getChildCount();
        if (n == 0) return;
        View last = row.getChildAt(n - 1);
        LinearLayout.LayoutParams lp = (LinearLayout.LayoutParams) last.getLayoutParams();
        lp.setMargins(lp.leftMargin, lp.topMargin, 0, lp.bottomMargin);
        last.setLayoutParams(lp);
    }

    private Button smallButton(String text, View.OnClickListener onClick) {
        Button b = baseChipButton(text, R.color.text_primary, 8, onClick);
        b.setEllipsize(android.text.TextUtils.TruncateAt.END);
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(0, dp(48), 1f);
        lp.setMargins(0, 0, dp(12), 0);
        b.setLayoutParams(lp);
        return b;
    }

    /** 卡片小按钮与弹窗 chipButton 共用的底座（样式只此一处）。 */
    private Button baseChipButton(String text, int textColorRes, int padDp,
                                  View.OnClickListener onClick) {
        Button b = new Button(this);
        b.setText(text);
        b.setTextSize(13);
        b.setSingleLine(true);
        b.setTextColor(getColor(textColorRes));
        b.setBackgroundResource(R.drawable.bg_chip);
        // 1.0.160：按钮按压晕开（16dp 圆角版，与 bg_chip 同弧度）。
        b.setForeground(getDrawable(R.drawable.fg_press_tint_chip));
        b.setStateListAnimator(null);
        b.setElevation(0f);
        b.setPadding(dp(padDp), 0, dp(padDp), 0);
        if (onClick != null) b.setOnClickListener(onClick);
        return b;
    }

    /** 主操作（立即运行/启动）：1.0.113 起与普通按钮同底同色，只加粗——
     * 用户要求按键不显示颜色，蓝底白字不再用。 */
    private Button smallButtonPrimary(String text, View.OnClickListener onClick) {
        Button b = smallButton(text, onClick);
        b.setTypeface(null, android.graphics.Typeface.BOLD);
        return b;
    }


    private void openEditService(Models.Svc s) {
        Intent i = new Intent(this, AddServiceActivity.class);
        i.putExtra("edit", true);
        i.putExtra("running", s.running);
        i.putExtra("id", s.id);
        i.putExtra("name", s.name);
        i.putExtra("kind", s.kind);
        i.putExtra("exe", s.exe);
        i.putExtra("args", s.args);
        i.putExtra("start_cmd", s.startCmd);
        i.putExtra("stop_cmd", s.stopCmd);
        i.putExtra("port", s.port);
        i.putExtra("url", s.url);
        i.putExtra("match", s.match);
        i.putExtra("dir", s.dir);
        i.putExtra("auto", s.auto);
        i.putExtra("restart", s.restart);
        i.putExtra("log", s.log);
        i.putExtra("log_dir", s.logDir); // 1.0.118：编辑时把日志目录带过去回填
        i.putExtra("icon", s.icon); // 1.0.74：编辑时把当前图标带过去回填选择器
        // 1.0.182：新功能字段回填
        i.putExtra("app_package", s.appPackage);
        i.putExtra("app_background", s.appBackground);
        i.putExtra("app_bg_mode", s.appBgMode);
        i.putExtra("app_service_class", s.appServiceClass);
        i.putExtra("health_kind", s.healthKind);
        i.putExtra("health_target", s.healthTarget);
        i.putExtra("health_interval_sec", s.healthIntervalSec);
        i.putExtra("health_fail_limit", s.healthFailLimit);
        i.putExtra("start_after_unlock", s.startAfterUnlock);
        i.putExtra("depends_on", s.dependsOn);
        i.putExtra("cond_charging", s.condCharging);
        i.putExtra("cond_wifi_ssid", s.condWifiSsid);
        i.putExtra("cond_time_start", s.condTimeStart);
        i.putExtra("cond_time_end", s.condTimeEnd);
        startActivity(i);
    }

    private void openEditTask(Models.Task t) {
        Intent i = new Intent(this, AddTaskActivity.class);
        i.putExtra("edit", true);
        i.putExtra("id", t.id);
        i.putExtra("name", t.name);
        i.putExtra("trigger", t.trigger);
        i.putExtra("cmd", t.cmd);
        i.putExtra("dir", t.dir);
        i.putExtra("timeout", t.timeoutSec);
        i.putExtra("enabled", t.enabled);
        i.putExtra("icon", t.icon); // 1.0.130：编辑时把当前任务图标带过去回填选择器
        i.putExtra("cond_charging", t.condCharging);
        i.putExtra("cond_wifi_ssid", t.condWifiSsid);
        i.putExtra("cond_unlock", t.condUnlock);
        i.putExtra("cond_miss", t.condMiss);
        i.putExtra("notify_fail_off", t.notifyFailOff);
        i.putExtra("wake_off", t.wakeOff);
        startActivity(i);
    }

    private void openTune(Models.Svc s) {
        Intent it = new Intent(this, TuneActivity.class);
        it.putExtra("id", s.id);
        it.putExtra("name", s.name);
        it.putExtra("restart", s.restart);
        it.putExtra("max_restarts", s.maxRestarts);
        it.putExtra("backoff_max_sec", s.backoffMaxSec);
        it.putExtra("stable_sec", s.stableSec);
        it.putExtra("stop_timeout_sec", s.stopTimeoutSec);
        it.putExtra("stop_signal", s.stopSignal);
        it.putExtra("start_delay_sec", s.startDelaySec);
        org.json.JSONArray envArr = new org.json.JSONArray();
        for (String e : s.env) envArr.put(e);
        it.putExtra("env_json", envArr.toString());
        startActivity(it);
    }

    private void openLog(String title, String path) {
        Intent it = new Intent(this, LogActivity.class);
        it.putExtra("title", title);
        it.putExtra("path", path);
        startActivity(it);
    }

    /** 服务面板（1.0.84 起）：全屏打开这个服务自带的网页面板。
     *  地址由 url/port 归一化出来；没填时卡片上根本不显示按钮，
     *  这里空串直接返回是防御。 */
    private void openPanel(Models.Svc s) {
        String url = PanelActivity.resolvePanelUrl(s.url, s.port);
        if (url.isEmpty()) return;
        Intent it = new Intent(this, PanelActivity.class);
        it.putExtra("panel_url", url);
        startActivity(it);
    }

    // ---------- 操作 ----------

    /** 通知被关时在设置页提示一行（J-P2-9）：权限被拒或 ayu_alert 渠道被用户禁掉，
     *  通知都会静默丢失；渠道还没建出来（一次通知都没发过）时不提示。 */
    private void refreshNotifyHint() {
        if (tvNotifyHint == null) return;
        boolean disabled = false;
        try {
            android.app.NotificationManager nm = (android.app.NotificationManager)
                    getSystemService(Context.NOTIFICATION_SERVICE);
            if (nm != null) {
                if (!nm.areNotificationsEnabled()) {
                    disabled = true;
                } else {
                    android.app.NotificationChannel ch = nm.getNotificationChannel("ayu_alert");
                    if (ch != null && ch.getImportance() == android.app.NotificationManager.IMPORTANCE_NONE) {
                        disabled = true;
                    }
                }
            }
        } catch (Exception e) {
            Log.w(TAG, "查通知状态失败", e);
        }
        tvNotifyHint.setVisibility(disabled ? View.VISIBLE : View.GONE);
        if (disabled) tvNotifyHint.setText("通知已关闭，服务异常与任务失败的提醒收不到，请在系统设置里打开本 App 的通知。");
    }

    /** Android 13+ 的通知权限：守护进程用 root 发系统通知也要这个包开着通知。
     *  只在没开时弹一次系统授权；拒绝了也不再追问（不再弹）。 */
    private void requestNotificationPermission() {
        // J-P2-1：弹过一次就记下来，拒绝后下次进 App 不再重弹（之前注释写“只弹一次”但没有持久化标记）。
        if (android.os.Build.VERSION.SDK_INT < 33) return;
        if (checkSelfPermission(android.Manifest.permission.POST_NOTIFICATIONS)
                == android.content.pm.PackageManager.PERMISSION_GRANTED) return;
        if (prefs().getBoolean("notification_prompt_shown", false)) return;
        prefs().edit().putBoolean("notification_prompt_shown", true).apply();
        requestPermissions(new String[]{android.Manifest.permission.POST_NOTIFICATIONS}, 1004);
    }

    private void runCmd(String cmd, String... args) {
        runCmd(cmd, null, args);
    }

    /** after：命令完成（无论成败）后在主线程跑一次，如恢复被禁用的图标。 */
    private void runCmd(String cmd, Runnable after, String... args) {
        DaemonClient c = client;
        if (c == null) {
            toast("守护进程还没连上");
            if (after != null) after.run();
            return;
        }
        // 同一命令还在执行时连点不重复发（重启/运行/删除连点两下
        // 原来会发两次）；after 照常回调，图标不卡在禁用态。
        final String flightKey = cmd + "\u0000" + java.util.Arrays.toString(args);
        if (!cmdsInFlight.add(flightKey)) {
            if (after != null) after.run();
            return;
        }
        // restart/stop/svc.del 都可能等服务停满 stopTimeoutSec，超时统一按
        // max(60, stopTimeoutSec + 15) 算（主线程先算好，后台线程不再读
        // report，免得和列表重排并发改 list 撞上）。
        final boolean svcCmd = "restart".equals(cmd) || "stop".equals(cmd)
                || "svc.del".equals(cmd);
        final int timeoutSec = svcCmd
                ? svcCmdTimeoutSec(args.length > 0 ? args[0] : "") : 0;
        new Thread(() -> {
            try {
                String msg = svcCmd
                        ? c.cmdTimeout(cmd, timeoutSec, args)
                        : c.cmd(cmd, args);
                UiHelper.runOnUiSafe(this, () -> {
                    if (!msg.isEmpty()) toast(msg);
                    refreshReport(false);
                    if (after != null) after.run();
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> {
                    toast("失败：" + e.getMessage());
                    refreshReport(false);
                    if (after != null) after.run();
                });
            } finally {
                cmdsInFlight.remove(flightKey);
            }
        }).start();
    }

    /** restart/stop/svc.del 超时按服务的 stopTimeoutSec 算：
     *  max(60, stopTimeoutSec + 15)。守护进程侧最坏耗时约 stopTimeout +
     *  2 秒 + waitReady 10 秒，写死 60 秒时 stopTimeout 拉大的服务会先
     *  超时报假失败、守护进程侧随后却执行成功。报告里找不到该服务时
     *  用默认 60 秒。 */
    private int svcCmdTimeoutSec(String svcId) {
        if (report != null) {
            for (Models.Svc s : report.services) {
                if (s.id.equals(svcId)) return Math.max(60, s.stopTimeoutSec + 15);
            }
        }
        return DaemonClient.RESTART_TIMEOUT_SEC;
    }

    private void confirmDeleteService(Models.Svc s) {
        // 1.0.132：client 还没连上（缓存刚画出来、live 还没到）时不弹确认框，
        // 直接提示；runCmd 里本来也有同样的 guard，这里提前拦是让用户不用多点一次确认。
        if (client == null) {
            toast("守护进程还没连上");
            return;
        }
        confirmDelete("确定删除服务「" + s.name + "」的登记吗？只删登记，不动文件。",
                () -> runCmd("svc.del", s.id));
    }

    private void confirmDeleteTask(Models.Task t) {
        // 1.0.132：同上，client 没连上时不弹确认框，直接提示。
        if (client == null) {
            toast("守护进程还没连上");
            return;
        }
        confirmDelete("确定删除任务「" + t.name + "」吗？",
                () -> runCmd("task.del", t.id));
    }

    /** D-J19：两处删除确认除文案与命令外完全相同，抽成一个。 */
    private void confirmDelete(String message, Runnable onDelete) {
        AlertDialog d = new AlertDialog.Builder(this)
                .setMessage(message)
                .setPositiveButton("删除", (dlg, w) -> onDelete.run())
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
    }

    /** 1.0.138：管理目录弹窗（Miuix 的做法：行 + 弹窗，输入框不再摆在页上）。
     *  1.0.144：原“配置目录”行已合并进管理目录行，弹窗标题跟着改成“管理目录”。
     *  输入框预填当前目录；“自动探测”把探测到的旧目录填进输入框（不关弹窗）；
     *  “切换到这个目录”走 saveDir（校验 + 新建确认 + 切换，全是旧逻辑）。 */
    private void showDirDialog() {
        final EditText et = new EditText(this);
        UiHelper.styleDialogInput(et);
        et.setText(rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir);
        et.setSingleLine(true);
        et.setInputType(android.text.InputType.TYPE_CLASS_TEXT
                | android.text.InputType.TYPE_TEXT_VARIATION_URI);
        et.setLayoutParams(new android.widget.FrameLayout.LayoutParams(
                android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                android.widget.FrameLayout.LayoutParams.WRAP_CONTENT));
        android.widget.FrameLayout container = new android.widget.FrameLayout(this);
        int pad = dp(20);
        container.setPadding(pad, dp(8), pad, 0);
        container.addView(et);
        AlertDialog d = new AlertDialog.Builder(this)
                .setTitle("管理目录")
                .setView(container)
                .setPositiveButton("切换到这个目录", null)
                .setNeutralButton("自动探测", null)
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
        // 校验失败不关弹窗（输入还在，用户改完再点）；校验过了才关。
        android.widget.Button positive = d.getButton(AlertDialog.BUTTON_POSITIVE);
        if (positive != null) positive.setOnClickListener(v -> {
            if (saveDir(et.getText().toString().trim())) d.dismiss();
        });
        // 自动探测：中性按钮默认点一下就关弹窗，要自己接管点击——探测到就填进输入框，不关弹窗。
        android.widget.Button neutral = d.getButton(AlertDialog.BUTTON_NEUTRAL);
        if (neutral != null) neutral.setOnClickListener(v -> probeDir(et));
    }

    /** 自动探测旧的配置目录，填进给定的输入框（1.0.138：弹窗版 probeDir）。 */
    private void probeDir(final EditText et) {
        new Thread(() -> {
            String found = DaemonManager.probeRoot(this);
            UiHelper.runOnUiSafe(this, () -> {
                if (found == null || found.isEmpty()) {
                    toast("没找到旧的管理目录，请手动填");
                } else {
                    et.setText(found);
                    toast("已填入：" + found);
                }
            });
        }).start();
    }

    /** 校验通过、已开始检查返回 true（弹窗可关）；校验失败返回 false，
     *  弹窗不关、输入保留。 */
    private boolean saveDir(String rawDir) {
        if (rawDir.isEmpty() || !rawDir.startsWith("/")) {
            toast("请填写绝对目录，比如 /data/local/tmp/My files");
            return false;
        }
        // 规范化：合并重复斜杠、去掉 "." 段与尾斜杠；".." 段一律拒绝——
        // 带 .. 的路径实际落点和写出来的不一样，管理目录不许这么绕。
        StringBuilder nb = new StringBuilder();
        for (String part : rawDir.split("/")) {
            if (part.isEmpty() || ".".equals(part)) continue;
            if ("..".equals(part)) {
                toast("管理目录不能含 ..");
                return false;
            }
            nb.append('/').append(part);
        }
        final String dir = nb.length() == 0 ? "/" : nb.toString();
        // A6-P2-9：目录名里的控制字符（换行/制表符等）既没被手拼 JSON
        // 转义、写出的 .last-dir 文件会是非法 JSON，开机自启静默失效；
        // 这里直接拒绝，seedBootSelection 再用 JSONObject 生成，双保险。
        for (int i = 0; i < dir.length(); i++) {
            if (Character.isISOControl(dir.charAt(i))) {
                toast("目录名不能含控制字符");
                return false;
            }
        }
        // "/" 与只有一级的目录不接受：根目录可写时守护进程会在 / 写 ayu.json、
        // 日志与运行状态；配置目录至少要两级。
        int depth = 0;
        for (String part : dir.split("/")) if (!part.isEmpty()) depth++;
        if (depth < 2) {
            toast("管理目录至少要两级，比如 /data/user_de/0/com.ayugo.manager/Ayu-go-app");
            return false;
        }
        if (dir.equals(DaemonManager.stripSlash(rootDir))) {
            toast("已经是这个目录了");
            return false;
        }
        showStatus("正在检查 " + dir + "…", false);
        new Thread(() -> {
            try {
                // 先校验目标目录再动旧守护进程：不存在、不可写时直接提示，不动旧守护进程。
                String probe = DaemonManager.runSu("test -d " + DaemonManager.shellQuote(dir)
                        + " && echo DIR; test -w " + DaemonManager.shellQuote(dir) + " && echo WRITABLE; true", 5);
                boolean exists = probe != null && probe.contains("DIR");
                boolean writable = exists && probe.contains("WRITABLE");
                if (exists && !writable) {
                    UiHelper.runOnUiSafe(this, () -> {
                        hideStatus();
                        toast("目标目录不可写，请检查路径");
                    });
                    return;
                }
                if (!exists) {
                    // 新目录：问一句再动手，避免手误把配置切到错地方
                    UiHelper.runOnUiSafe(this, () -> {
                        hideStatus();
                        AlertDialog d = new AlertDialog.Builder(MainActivity.this)
                                .setMessage("目录 " + dir + " 不存在，是否新建并切换过去？新建后是空配置，原来的服务要重新添加。")
                                .setPositiveButton("新建并切换", (dlg, w) -> doSaveDir(dir))
                                .setNegativeButton("取消", null)
                                .create();
                        UiHelper.showSolidDialog(d);
                    });
                    return;
                }
                doSaveDir(dir);
            } catch (Exception e) {
                // A7-P2-12：检查失败无条件提示——用户主动点了保存，状态条消失后
                // 不能静默。root 提示只弹一次的规则管的是授权弹窗，不管这条失败反馈。
                UiHelper.runOnUiSafe(this, () -> {
                    hideStatus();
                    toast("检查失败，请重试");
                });
            }
        }).start();
        return true;
    }

    /** 真正执行切换：建目标目录 → 停旧守护进程 → 换目录 → 重写开机脚本 → 重新拉起。
     * 新目录由 bootstrap(dir) 显式传进去，成功后它自己会把 root_dir 写进偏好；
     * 这里不提前写，失败了不留脏偏好，下次启动还用旧目录。 */
    private void doSaveDir(String dir) {
        // P0-1：doSaveDir 可能从 saveDir 的工作线程调进来，视图只能在主线程碰，
        // 直接 showStatus 会抛 CalledFromWrongThreadException 让目录切换失败。
        UiHelper.runOnUiSafe(this, () -> showStatus("正在切换到 " + dir + "…", false));
        new Thread(() -> {
            try {
                // 先建好目标目录并确认可写，建不出来就别动旧守护进程。
                if (DaemonManager.runSu("mkdir -p " + DaemonManager.shellQuote(dir)
                        + " && test -w " + DaemonManager.shellQuote(dir) + " && echo OK", 5) == null) {
                    UiHelper.runOnUiSafe(this, () -> {
                        showStatus("目录 " + dir + " 建不出来或不可写，这次先不切", true);
                        toast("目标目录建不出来或不可写");
                    });
                    return;
                }
                // J5-P2-5：rootDir 为空时不能拿它去停守护进程——findDaemonProc("")
                // 以前会回退到 ps 里第一个进程，可能停错别的目录的守护进程。
                // 先 probeRoot() 确认当前目录，确认不了就拒绝切换。
                String curRoot = rootDir;
                if (curRoot == null || curRoot.isEmpty()) {
                    curRoot = DaemonManager.probeRoot(MainActivity.this);
                    if (curRoot == null || curRoot.isEmpty()) {
                        UiHelper.runOnUiSafe(this, () -> {
                            showStatus("当前管理目录确认不了，这次先不切", true);
                            toast("当前管理目录确认不了，请先在设置页自动探测一次");
                        });
                        return;
                    }
                }
                // 先停掉当前守护进程，再起新目录的；停不掉就不切，怕两个守护进程同时管服务。
                DaemonClient c = client;
                if (c != null) {
                    try { c.cmd("quit"); } catch (Exception ignored) {}
                }
                // J5-P2-4：按 PID 等旧守护进程退出（quit 后最多 3 秒），不再 30 次
                // 全量 ps 轮询；后面按目录再查一次兜底，没死透的再走 kill。
                DaemonManager.DaemonProc old = DaemonManager.findDaemonProc(curRoot);
                if (old != null) DaemonManager.waitPidGone(old.pid, 3000);
                DaemonManager.DaemonProc leftover = DaemonManager.findDaemonProc(curRoot);
                if (leftover != null && !DaemonManager.killDaemonAndWait(leftover)) {
                    UiHelper.runOnUiSafe(this, () -> {
                        // 旧守护进程还在：App 实际上已经管不了它了，client 置空、开关置关，
                        // 状态条留着（带重试），别只 hideStatus + toast 就完了。
                        client = null;
                        setDaemonSwitch(false);
                        showStatus("旧守护进程停不掉，这次先不切，点重试可以再试一次", true);
                        toast("旧守护进程停不掉，这次先不切");
                    });
                    return;
                }
                client = null;
                // 配置目录换了，开机脚本里的 --dir 也要跟着换，不然重启后起的是旧目录
                if (DaemonManager.runSu("test -x " + BOOT_SCRIPT + " && echo OK", 5) != null) {
                    boolean scriptOk = writeBootScript(dir);
                    boolean seedOk = seedBootSelection(dir);
                    if (!scriptOk || !seedOk) {
                        UiHelper.runOnUiSafe(this, () -> toast("开机脚本没改成功，重启后仍会用旧目录拉守护进程"));
                    }
                }
                UiHelper.runOnUiSafe(this, () -> bootstrap(dir));
            } catch (Exception e) {
                // 没给 root 时不重复提示：提示只在第一次进软件时出现一次。
                boolean hasRoot = DaemonManager.hasRoot();
                UiHelper.runOnUiSafe(this, () -> {
                    showStatus("切换失败：" + e.getMessage(), true);
                    if (hasRoot) toast("切换失败：" + e.getMessage());
                });
            }
        }).start();
    }

    // ---------- 开机自启 ----------

    // 把“记住的目录”写进管理目录（1.0.152：选择文件搬进 Root/运行状态/，
    // <Root>/运行状态/Ayu-go.last-dir.0.json，不再放开机二进制旁边），
    // 开机时守护进程靠它发现目录。文件须 root 所有、0600，守护进程才会认。
    // A6-P2-9：用 JSONObject 生成，天然转义控制字符——手拼 JSON 只转义
    // 了 \ 与 "，目录名里的换行会把文件写成非法 JSON，开机自启静默失效。
    private boolean seedBootSelection(String root) {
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

    private boolean writeBootScript(String root) {
        return writeBootScriptStatic(this, root);
    }

    /** 写开机脚本（静态版，供 syncBootBinaryLocked 在 UpgradeReceiver 里
     *  重写旧脚本时用；实例方法只是它的委托）。 */
    private static boolean writeBootScriptStatic(Context ctx, String root) {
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
    private static String bootScriptTextStatic(String root) {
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
    private static String parseBootScriptRoot(String script) {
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
    private static String mapLegacyBootRoot(String root) {
        if ("/data/local/tmp/Ayu-go-app".equals(root)) return DaemonManager.FIXED_ROOT;
        return root;
    }

    private static void syncBootBinaryLocked(Context ctx) {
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
    private static void recordBootBinSynced(SharedPreferences prefs) {
        String sha = DaemonManager.sha256File(new java.io.File(DaemonManager.DE_BIN));
        SharedPreferences.Editor ed = prefs.edit()
                .putString("boot_bin_synced_daemon_version", DaemonManager.VERSION);
        if (sha != null) ed.putString("boot_bin_synced_sha256", sha);
        ed.apply();
    }

    private void refreshAutostartState() {
        // 正在改开机自启时别用一轮旧读数把它推回去：等 setAutostart 自己把开关拨到最终位置。
        if (autostartBusy || autostartCheckRunning) return;
        long now = android.os.SystemClock.elapsedRealtime();
        if (now - lastAutostartCheckMs < 15000) return;
        lastAutostartCheckMs = now;
        autostartCheckRunning = true;
        new Thread(() -> {
          try {
            String out = DaemonManager.runSu(
                    "test -x " + BOOT_SCRIPT + " && echo SCRIPT=1 || echo SCRIPT=0; "
                    + "test -x " + DaemonManager.DE_BIN + " && echo BIN=1 || echo BIN=0", 10);
            // su 没返回是未知状态，不是“没开”：不动开关，也不把缓存写成 false。
            if (out == null) return;
            boolean script = out.contains("SCRIPT=1");
            boolean bin = out.contains("BIN=1");
            // 开机自启开着时顺手把开机二进制同步到当前版（1.0.126：以前只在拨开关
            // 时拷，升级后 /data/local/tmp/Ayu-go 一直停在旧版，实测曾为 2.1.26）。
            // 1.0.153：工作/开机二进制是同一份 DE 文件，同步只做版本门与旧脚本重写。
            if (script) syncBootBinary(MainActivity.this);
            UiHelper.runOnUiSafe(this, () -> {
                prefs().edit().putBoolean("autostart_cached", script).apply();
                setAutostartDisplay(script);
                // 脚本在、二进制不见了是异常态：副文已去掉，改 toast 明说修复办法，
                // 别让开关显示已开启、开机却拉不起来还一声不吭。
                if (script && !bin) {
                    toast("开机脚本在，但二进制不见了，关掉再打开一次开关可以修复");
                }
            });
          } finally {
            autostartCheckRunning = false;
          }
        }).start();
    }

    private void setAutostart(boolean enable) {
        if (autostartBusy) {
            // 正在操作中，这次拨动不算：开关拨回原值，别让它停在新位置误导人。
            setAutostartDisplay(!enable);
            return;
        }
        autostartBusy = true;
        // 操作期间禁用开关，免得连拨把状态拨乱；finally 里恢复。
        if (swAutostart != null) {
            swAutostart.setEnabled(false);
            // 1.0.74：禁用前先把拇指定在最终位置，不然禁用那一刻拇指停在半路、灰着显示成拖影。
            swAutostart.jumpDrawablesToCurrentState();
        }
        new Thread(() -> {
            try {
                // 没给 root 时不弹窗、不提示：开关悄悄弹回去就行，提示只在第一次进软件时出现一次。
                if (!DaemonManager.hasRoot()) {
                    UiHelper.runOnUiSafe(this, () -> setAutostartDisplay(!enable));
                    return;
                }
                if (enable) {
                    String bin = DaemonManager.extractBinary(this);
                    if (bin == null) throw new Exception("内嵌的 Ayu-go 解不出来，请重装 App");
                    // 1.0.153：解出的二进制就是 DE 开机二进制（同一份），
                    // 不再往 /tmp 拷；这里只验版本（extractBinary 已验过，
                    // 再验一次是双保险）。
                    String verOut = DaemonManager.runSu(DaemonManager.shellQuote(bin) + " version", 5);
                    if (verOut == null || !verOut.contains("Ayu-go " + DaemonManager.VERSION)) {
                        throw new Exception("解出的二进制跑不起来或版本不对");
                    }
                    String root = rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir;
                    if (!seedBootSelection(root)) throw new Exception("记住的目录写不进去");
                    if (!writeBootScript(root)) throw new Exception("/data/adb/service.d 写不进去");
                    UiHelper.runOnUiSafe(this, () -> {
                        prefs().edit().putBoolean("autostart_cached", true).apply();
                        setAutostartDisplay(true);
                        toast("开机自启已开启，重启手机就生效");
                    });
                } else {
                    DaemonManager.runSu("rm -f " + BOOT_SCRIPT, 5);
                    if (DaemonManager.runSu("test ! -e " + BOOT_SCRIPT + " && echo OK", 5) == null) {
                        throw new Exception("脚本删不掉");
                    }
                    UiHelper.runOnUiSafe(this, () -> {
                        prefs().edit().putBoolean("autostart_cached", false).apply();
                        setAutostartDisplay(false);
                        toast("开机自启已关闭");
                    });
                }
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> {
                    setAutostartDisplay(!enable);
                    toast("开机自启设置失败：" + e.getMessage());
                });
            } finally {
                UiHelper.runOnUiSafe(this, () -> {
                    autostartBusy = false;
                    if (swAutostart != null) swAutostart.setEnabled(true);
                });
            }
        }).start();
    }

    /** 守护进程开关关掉时：退出守护进程（服务继续跑，只是 App 不管了）。
     * 再打开开关就重新拉起。不弹确认框，随时能再打开。 */
    private void quitDaemon() {
        DaemonClient c = client;
        if (c == null) {
            // 守护进程本来就没连上：关意图要留存，不然随后成功的 bootstrap 回调
            // 会无条件把开关推回开。
            daemonWanted = false;
            setDaemonSwitch(false);
            return;
        }
        new Thread(() -> {
            // A8-P2-8：quit 失败不能当成已退出——ping 核实一次。
            // quit 发出去了但桥丢了响应、守护进程实际已死时，ping
            // 不通，同样算死，别把已死的守护进程报成活着。
            boolean dead = false;
            // J9-P2-1：发 quit 紧贴着再查一次——线程启动后用户可能已拨回开、
            // 新 bootstrap 已复用同一个守护进程连上，旧 quit 不能杀掉它。
            if (daemonWanted || client != c) return;
            try { c.cmd("quit"); dead = true; } catch (Exception ignored) {}
            if (!dead) {
                boolean alive = false;
                try { c.ping(); alive = true; } catch (Exception ignored2) {}
                dead = !alive;
            }
            final boolean daemonDead = dead;
            UiHelper.runOnUiSafe(this, () -> {
                // 期间已经重连或换了 client（比如用户又把开关拨回开）：不是自己的就别动。
                if (client != c) return;
                if (!daemonDead) {
                    // 守护进程还活着：别谎称已退出。开关推回开（字段与
                    // 偏好一起恢复，不然下次 applyReport 又会清掉 client），
                    // 守护进程留待用户再拨开关重试。
                    daemonWanted = true;
                    setDaemonSwitch(true);
                    toast("退出失败，请重试");
                    return;
                }
                client = null;
                setKsuStatus(2, "守护进程已退出");
                setDaemonSwitch(false);
                setSettingsDaemon(false, rootDir, lastConfigPath);
                // 1.0.60：拨开关关守护进程时不弹“守护进程已退出…”浮动提示，
                // 状态栏和设置页的状态文字已经说明了。
            });
        }).start();
    }

    /** 监督间隔弹窗：设置页一行，点开只设置监督间隔；
     *  条件检查间隔不再出现在界面上，保存也不再写旧 cond 字段。 */
    private void showIntervalDialog() {
        android.widget.LinearLayout layout = new android.widget.LinearLayout(this);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = dp(20);
        layout.setPadding(pad, dp(8), pad, 0);
        final EditText etCheck = intervalInput(report != null ? report.checkSec : 0, "10–3600");
        layout.addView(intervalLabel("监督间隔，单位秒"));
        layout.addView(etCheck);
        AlertDialog d = new AlertDialog.Builder(this)
                .setTitle("监督间隔")
                .setView(layout)
                .setPositiveButton("保存", null)
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
        // 校验失败不关弹窗，输入保留改完再保存。
        android.widget.Button positive = d.getButton(AlertDialog.BUTTON_POSITIVE);
        if (positive != null) positive.setOnClickListener(v -> {
            if (saveInterval(etCheck.getText().toString().trim())) d.dismiss();
        });
    }

    private android.widget.TextView intervalLabel(String text) {
        android.widget.TextView tv = new android.widget.TextView(this);
        tv.setText(text);
        tv.setTextSize(16);
        tv.setTextColor(getColor(R.color.text_primary));
        return tv;
    }

    private EditText intervalInput(int sec, String hint) {
        final EditText et = new EditText(this);
        UiHelper.styleDialogInput(et);
        // 没连上守护进程时不知道当前间隔，留空不瞎填。
        et.setText(sec > 0 ? String.valueOf(sec) : "");
        et.setHint(hint);
        et.setSingleLine(true);
        et.setInputType(android.text.InputType.TYPE_CLASS_NUMBER);
        return et;
    }

    /** 只校验、保存监督间隔（10–3600 秒）；旧 cond 字段不再从界面写。
     *  校验通过、已发出保存返回 true；校验失败/没连上返回 false，弹窗不关。 */
    private boolean saveInterval(String check) {
        int nCheck;
        try {
            nCheck = Integer.parseInt(check);
        } catch (Exception e) { toast("请输入数字"); return false; }
        if (nCheck < 10 || nCheck > 3600) { toast("监督间隔只能是 10-3600 秒"); return false; }
        DaemonClient c = client;
        if (c == null) { toast("守护进程还没连上"); return false; }
        new Thread(() -> {
            try {
                c.cmd("sched.check", String.valueOf(nCheck));
                UiHelper.runOnUiSafe(this, () -> {
                    toast("已保存");
                    refreshReport(false);
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> {
                    toast("失败：" + e.getMessage());
                    refreshReport(false);
                });
            }
        }).start();
        return true;
    }

    // ============ 1.0.144：三行新功能（日志自动清理 / 检查更新 / 配置导出与导入） ============

    /** 日志自动清理弹窗：已开启/已关闭 pill（点行切换）+ 自定义天数。
     *  状态与天数预填报告里的当前设定；没连上守护进程时按守护进程默认（开、30 天）填。
     *  保存走 logs.cleanup.set；“立即清理一次”走 logs.cleanup，不看开关状态。 */
    private void showLogCleanupDialog() {
        android.widget.LinearLayout layout = new android.widget.LinearLayout(this);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = dp(20);
        layout.setPadding(pad, dp(8), pad, 0);
        // 状态行：标题 + pill，点整行切换。
        android.widget.LinearLayout swRow = new android.widget.LinearLayout(this);
        swRow.setOrientation(android.widget.LinearLayout.HORIZONTAL);
        swRow.setGravity(android.view.Gravity.CENTER_VERTICAL);
        swRow.setClickable(true);
        swRow.setFocusable(true);
        swRow.setPadding(0, dp(10), 0, dp(10));
        android.widget.TextView swLabel = new android.widget.TextView(this);
        swLabel.setText("自动清理");
        swLabel.setTextSize(16);
        swLabel.setTextColor(getColor(R.color.text_primary));
        swRow.addView(swLabel, new android.widget.LinearLayout.LayoutParams(0,
                android.widget.LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        final boolean[] cleanupOn = {report != null ? report.logCleanupEnabled : true};
        final TextView pill = new TextView(this);
        pill.setTextSize(14);
        pill.setPadding(dp(14), dp(6), dp(14), dp(6));
        updatePill(pill, cleanupOn[0]);
        swRow.addView(pill);
        swRow.setOnClickListener(v -> {
            cleanupOn[0] = !cleanupOn[0];
            updatePill(pill, cleanupOn[0]);
        });
        layout.addView(swRow);
        // 自定义天数行。
        android.widget.TextView daysLabel = new android.widget.TextView(this);
        daysLabel.setText("自定义天数");
        daysLabel.setTextSize(16);
        daysLabel.setTextColor(getColor(R.color.text_primary));
        android.widget.LinearLayout.LayoutParams daysLabelLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.MATCH_PARENT,
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT);
        daysLabelLp.topMargin = dp(16);
        layout.addView(daysLabel, daysLabelLp);
        final EditText et = new EditText(this);
        UiHelper.styleDialogInput(et);
        et.setText(report != null ? String.valueOf(report.logCleanupDays) : "30");
        et.setHint("1–365");
        et.setSingleLine(true);
        et.setInputType(android.text.InputType.TYPE_CLASS_NUMBER);
        layout.addView(et);
        AlertDialog d = new AlertDialog.Builder(this)
                .setTitle("日志自动清理")
                .setView(layout)
                .setPositiveButton("保存", null)
                .setNeutralButton("立即清理一次", null)
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
        // 校验失败不关弹窗，输入保留改完再保存。
        android.widget.Button positive = d.getButton(AlertDialog.BUTTON_POSITIVE);
        if (positive != null) positive.setOnClickListener(v -> {
            if (saveLogCleanup(cleanupOn[0], et.getText().toString().trim())) d.dismiss();
        });
        // “立即清理一次”是中性按钮，默认点一下就关弹窗，要自己接管点击——
        // 清完只弹“已清理”，不关弹窗（用户可能还要改天数保存）。
        android.widget.Button neutral = d.getButton(AlertDialog.BUTTON_NEUTRAL);
        if (neutral != null) neutral.setOnClickListener(v -> cleanupLogsNow());
    }

    /** 日志清理设定保存（校验 1–365 天；守护进程侧同款校验，App 先拦一次）。
     *  校验通过、已发出保存返回 true；校验失败/没连上返回 false，弹窗不关。 */
    private boolean saveLogCleanup(boolean enabled, String v) {
        int n;
        try { n = Integer.parseInt(v); } catch (Exception e) { toast("请输入天数"); return false; }
        if (n < 1 || n > 365) { toast("天数只能是 1-365 天"); return false; }
        DaemonClient c = client;
        if (c == null) { toast("守护进程还没连上"); return false; }
        new Thread(() -> {
            try {
                org.json.JSONObject data = new org.json.JSONObject();
                data.put("enabled", enabled);
                data.put("days", n);
                c.cmdData("logs.cleanup.set", data);
                UiHelper.runOnUiSafe(this, () -> {
                    toast("已保存");
                    refreshReport(false);
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> toast("失败：" + e.getMessage()));
            }
        }).start();
        return true;
    }

    /** 立即清理一次：不看开关状态，按守护进程返回的结果弹真实提示。
     *  1.0.145：原来不管返回什么都弹“已清理”，删 0 个时跟失败没区别、看着像没效果；
     *  现在删掉或截断了文件就报个数，一个都没动就明说“没有可清理的日志”。 */
    private void cleanupLogsNow() {
        DaemonClient c = client;
        if (c == null) { toast("守护进程还没连上"); return; }
        new Thread(() -> {
            try {
                org.json.JSONObject resp = c.cmdFull("logs.cleanup", null);
                org.json.JSONObject data = resp.optJSONObject("data");
                int n = 0;
                if (data != null) n = data.optInt("deleted", 0) + data.optInt("truncated", 0);
                final String msg = n > 0 ? "已清理 " + n + " 个文件" : "没有可清理的日志";
                UiHelper.runOnUiSafe(this, () -> {
                    toast(msg);
                    refreshReport(false);
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> toast("失败：" + e.getMessage()));
            }
        }).start();
    }

    /** 检查更新弹窗：先显示“正在检查…”，后台查 GitHub 最新 Release 再换文案。
     *  有新版且没被忽略时关掉本弹窗、改弹更新弹窗（更新 / 忽略）；已是最新、
     *  被忽略过、失败都只在本弹窗里换一行文案。没下到 APK 地址时退回旧的
     *  [查看]（浏览器打开 release 页），不让更新卡住。 */
    private void showCheckUpdateDialog() {
        android.widget.LinearLayout layout = new android.widget.LinearLayout(this);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = dp(20);
        layout.setPadding(pad, dp(12), pad, dp(4));
        final android.widget.TextView tv = new android.widget.TextView(this);
        tv.setText("正在检查…");
        tv.setTextSize(16);
        tv.setTextColor(getColor(R.color.text_primary));
        layout.addView(tv);
        final android.widget.Button viewBtn = chipButton("查看", null);
        viewBtn.setVisibility(android.view.View.GONE);
        android.widget.LinearLayout.LayoutParams btnLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT,
                        dp(48));
        btnLp.topMargin = dp(12);
        viewBtn.setLayoutParams(btnLp);
        layout.addView(viewBtn);
        final AlertDialog d = new AlertDialog.Builder(this)
                .setTitle("检查更新")
                .setView(layout)
                .setNegativeButton("关闭", null)
                .create();
        UiHelper.showSolidDialog(d);
        new Thread(() -> {
            String result = null;
            String tag = null;
            String url = null;
            String apkUrl = null;
            String err = null;
            try {
                org.json.JSONObject latest = fetchLatestRelease();
                tag = latest.optString("tag_name", "").trim();
                if (tag.startsWith("v") || tag.startsWith("V")) tag = tag.substring(1);
                String cur = currentAppVersion();
                if (tag.isEmpty() || cur.isEmpty()) {
                    err = "没读到版本号";
                } else if (isNewerVersion(tag, cur)) {
                    if (tag.equals(prefs().getString(IGNORED_UPDATE_KEY, ""))) {
                        // 忽略过的版：不再弹更新提示，按已是最新处理。
                        result = "已是最新版本 " + cur;
                    } else {
                        result = "发现新版本 " + tag;
                        url = latest.optString("html_url", "");
                        apkUrl = apkAssetUrl(latest);
                    }
                } else {
                    // 远端版本反而旧（比如装了测试版）：按已是最新处理，别误导用户降级。
                    result = "已是最新版本 " + cur;
                }
            } catch (Exception e) {
                err = e.getMessage();
            }
            final String fResult = result;
            final String fTag = tag;
            final String fUrl = url;
            final String fApkUrl = apkUrl;
            final String fErr = err;
            UiHelper.runOnUiSafe(this, () -> {
                if (!d.isShowing()) return;
                if (fErr != null) {
                    tv.setText("检查失败，请检查网络");
                } else if (fApkUrl != null && !fApkUrl.isEmpty()) {
                    d.dismiss();
                    showUpdateDialog(fTag, fApkUrl);
                } else {
                    tv.setText(fResult);
                    if (fUrl != null && !fUrl.isEmpty()) {
                        viewBtn.setVisibility(android.view.View.VISIBLE);
                        viewBtn.setOnClickListener(v -> {
                            d.dismiss();
                            openExternal(fUrl);
                        });
                    }
                }
            });
        }).start();
    }

    /** 从 releases/latest 的 assets 里找 Ayu-go-native.apk 的下载地址；
     *  找不到返回 ""（调用方退回 [查看]，不当作可下载的更新）。 */
    private static String apkAssetUrl(org.json.JSONObject latest) {
        try {
            org.json.JSONArray assets = latest.optJSONArray("assets");
            if (assets == null) return "";
            for (int i = 0; i < assets.length(); i++) {
                org.json.JSONObject a = assets.optJSONObject(i);
                if (a == null) continue;
                if ("Ayu-go-native.apk".equals(a.optString("name", ""))) {
                    return a.optString("browser_download_url", "");
                }
            }
        } catch (Exception e) {
            // 解析失败就当没有下载地址，别因为一个字段坏了整个检查。
        }
        return "";
    }

    /** 在线更新弹窗（1.0.158）：标题 + 一行短文案，更新 / 忽略两个同色按钮并排。
     *  更新：下载 APK 再走 PackageInstaller 安装；忽略：记下这个版本，下次不再提示。 */
    private void showUpdateDialog(final String tag, final String apkUrl) {
        android.widget.LinearLayout layout = new android.widget.LinearLayout(this);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = dp(20);
        layout.setPadding(pad, dp(8), pad, dp(4));
        android.widget.TextView tv = new android.widget.TextView(this);
        tv.setText("是否下载并安装更新？");
        tv.setTextSize(16);
        tv.setTextColor(getColor(R.color.text_primary));
        layout.addView(tv);
        android.widget.Button updateBtn = chipButton("更新", null);
        android.widget.Button ignoreBtn = chipButton("忽略", null);
        android.widget.LinearLayout btnRow = new android.widget.LinearLayout(this);
        btnRow.setOrientation(android.widget.LinearLayout.HORIZONTAL);
        android.widget.LinearLayout.LayoutParams updateLp =
                new android.widget.LinearLayout.LayoutParams(0, dp(48), 1);
        updateLp.rightMargin = dp(6);
        updateBtn.setLayoutParams(updateLp);
        android.widget.LinearLayout.LayoutParams ignoreLp =
                new android.widget.LinearLayout.LayoutParams(0, dp(48), 1);
        ignoreLp.leftMargin = dp(6);
        ignoreBtn.setLayoutParams(ignoreLp);
        btnRow.addView(updateBtn);
        btnRow.addView(ignoreBtn);
        android.widget.LinearLayout.LayoutParams rowLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.MATCH_PARENT,
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT);
        rowLp.topMargin = dp(12);
        btnRow.setLayoutParams(rowLp);
        layout.addView(btnRow);
        final AlertDialog d = new AlertDialog.Builder(this)
                .setTitle("发现新版本 v" + tag)
                .setView(layout)
                .create();
        updateBtn.setOnClickListener(v -> {
            d.dismiss();
            startUpdateDownload(tag, apkUrl);
        });
        ignoreBtn.setOnClickListener(v -> {
            prefs().edit().putString(IGNORED_UPDATE_KEY, tag).apply();
            d.dismiss();
            toast("已忽略 v" + tag);
        });
        UiHelper.showSolidDialog(d);
    }

    /** 下载新版 APK（1.0.158）：HttpURLConnection 拉 browser_download_url
     *  （GitHub 会 302 到文件直链，默认跟随跳转），存到 App 缓存目录；
     *  进度条 + 百分比，取消就断开并删掉未下完的文件。下完走安装。 */
    private void startUpdateDownload(final String tag, final String apkUrl) {
        final java.io.File apkFile = new java.io.File(getCacheDir(), UPDATE_APK_NAME);
        android.widget.LinearLayout layout = new android.widget.LinearLayout(this);
        layout.setOrientation(android.widget.LinearLayout.VERTICAL);
        int pad = dp(20);
        layout.setPadding(pad, dp(12), pad, dp(4));
        final android.widget.TextView tv = new android.widget.TextView(this);
        tv.setText("正在下载 v" + tag + "…");
        tv.setTextSize(16);
        tv.setTextColor(getColor(R.color.text_primary));
        layout.addView(tv);
        final android.widget.ProgressBar bar = new android.widget.ProgressBar(
                this, null, android.R.attr.progressBarStyleHorizontal);
        bar.setMax(100);
        android.widget.LinearLayout.LayoutParams barLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.MATCH_PARENT, dp(6));
        barLp.topMargin = dp(12);
        bar.setLayoutParams(barLp);
        layout.addView(bar);
        final android.widget.Button cancelBtn = chipButton("取消", null);
        android.widget.LinearLayout.LayoutParams cancelLp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT, dp(48));
        cancelLp.topMargin = dp(12);
        cancelBtn.setLayoutParams(cancelLp);
        layout.addView(cancelBtn);
        final AlertDialog d = new AlertDialog.Builder(this)
                .setTitle("下载更新")
                .setView(layout)
                .setCancelable(false)
                .create();
        final java.net.HttpURLConnection[] connHolder = new java.net.HttpURLConnection[1];
        // UI 线程写、下载线程读：用 AtomicBoolean 保证可见性
        // （boolean[] 数组元素没有 volatile 语义，取消可能迟迟不被看见）。
        final java.util.concurrent.atomic.AtomicBoolean cancelled =
                new java.util.concurrent.atomic.AtomicBoolean(false);
        cancelBtn.setOnClickListener(v -> {
            cancelled.set(true);
            if (connHolder[0] != null) connHolder[0].disconnect();
            d.dismiss();
            apkFile.delete();
            toast("已取消下载");
        });
        UiHelper.showSolidDialog(d);
        new Thread(() -> {
            try {
                if (apkUrl == null || !apkUrl.startsWith("https://")) {
                    throw new Exception("下载地址不是 https");
                }
                java.net.URL url = new java.net.URL(apkUrl);
                java.net.HttpURLConnection c = (java.net.HttpURLConnection) url.openConnection();
                connHolder[0] = c;
                c.setConnectTimeout(15000);
                c.setReadTimeout(30000);
                c.setRequestMethod("GET");
                c.setInstanceFollowRedirects(true);
                c.setRequestProperty("User-Agent", "Ayu-go");
                int code = c.getResponseCode();
                if (code != 200) throw new Exception("下载返回 " + code);
                long total = c.getContentLengthLong();
                long done = 0;
                final int[] lastPct = new int[]{-1};
                try (java.io.InputStream in = c.getInputStream();
                     java.io.FileOutputStream out = new java.io.FileOutputStream(apkFile)) {
                    byte[] buf = new byte[65536];
                    int n;
                    while ((n = in.read(buf)) > 0) {
                        if (cancelled.get()) return;
                        out.write(buf, 0, n);
                        done += n;
                        if (done > (200L << 20)) throw new Exception("下载文件过大");
                        if (total > 0) {
                            final int pct = (int) Math.min(100, done * 100 / total);
                            // 百分比没变就不往主线程排回调（64KB 一块，
                            // 原来每块都排一次 setText）。
                            if (pct != lastPct[0]) {
                                lastPct[0] = pct;
                                UiHelper.runOnUiSafe(this, () -> {
                                    bar.setProgress(pct);
                                    tv.setText("正在下载 v" + tag + " " + pct + "%");
                                });
                            }
                        }
                    }
                }
                if (cancelled.get()) return;
                // 流提前结束（断网截断）时别拿半截 APK 去装。
                if (total > 0 && done != total) throw new Exception("下载不完整");
                if (done == 0) throw new Exception("下载为空");
                // 装之前核对包名与版本：资产被换/下错文件时别把
                // 别的 APK 送进安装器（系统确认界面之外再拦一道）。
                android.content.pm.PackageInfo archive =
                        getPackageManager().getPackageArchiveInfo(apkFile.getAbsolutePath(), 0);
                if (archive == null || !getPackageName().equals(archive.packageName)
                        || !tag.equals(archive.versionName)) {
                    throw new Exception("下载的安装包与版本对不上");
                }
                UiHelper.runOnUiSafe(this, () -> {
                    if (!d.isShowing()) return;
                    d.dismiss();
                    installUpdate(apkFile);
                });
            } catch (Exception e) {
                if (cancelled.get()) return;
                apkFile.delete();
                UiHelper.runOnUiSafe(this, () -> {
                    if (d.isShowing()) d.dismiss();
                    toast("下载失败，请检查网络");
                });
            }
        }).start();
    }

    /** 安装已下载的 APK（1.0.158）：走 PackageInstaller（系统自带安装确认界面），
     *  不用 FileProvider / 不用 AndroidX。没开“安装未知应用”时先带用户去系统
     *  设置里开，回来后再继续装。 */
    private void installUpdate(java.io.File apkFile) {
        if (!getPackageManager().canRequestPackageInstalls()) {
            pendingUpdateApk = apkFile;
            toast("请先允许 Ayu-go 安装未知应用");
            try {
                Intent intent = new Intent(android.provider.Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES);
                intent.setData(android.net.Uri.parse("package:" + getPackageName()));
                startActivityForResult(intent, UNKNOWN_APP_SOURCES_REQ);
            } catch (Exception e) {
                toast("打不开设置页，请在系统设置里允许 Ayu-go 安装未知应用");
            }
            return;
        }
        doInstallUpdate(apkFile);
    }

    /** 把 APK 字节写进 PackageInstaller 会话并提交（1.0.158）。
     *  系统随后弹安装确认界面；结果回执到 InstallReceiver。 */
    private void doInstallUpdate(final java.io.File apkFile) {
        new Thread(() -> {
            android.content.pm.PackageInstaller installer = getPackageManager().getPackageInstaller();
            android.content.pm.PackageInstaller.Session session = null;
            try {
                android.content.pm.PackageInstaller.SessionParams params =
                        new android.content.pm.PackageInstaller.SessionParams(
                                android.content.pm.PackageInstaller.SessionParams.MODE_FULL_INSTALL);
                int sessionId = installer.createSession(params);
                session = installer.openSession(sessionId);
                try (java.io.InputStream in = new java.io.FileInputStream(apkFile);
                     java.io.OutputStream out = session.openWrite("package", 0, apkFile.length())) {
                    byte[] buf = new byte[65536];
                    int n;
                    while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
                    session.fsync(out);
                }
                Intent intent = new Intent(this, InstallReceiver.class);
                android.app.PendingIntent pi = android.app.PendingIntent.getBroadcast(
                        this, sessionId, intent,
                        android.app.PendingIntent.FLAG_UPDATE_CURRENT | android.app.PendingIntent.FLAG_MUTABLE);
                session.commit(pi.getIntentSender());
                session.close();
                session = null;
            } catch (Exception e) {
                if (session != null) {
                    try { session.abandon(); } catch (Exception ignored) {}
                }
                UiHelper.runOnUiSafe(this, () -> toast("安装失败：" + e.getMessage()));
            }
        }).start();
    }

    /** 查 GitHub 最新 Release（api.github.com，INTERNET 权限早已声明）。
     *  必须带 User-Agent，否则 GitHub 直接 403。 */
    private org.json.JSONObject fetchLatestRelease() throws Exception {
        java.net.URL url = new java.net.URL("https://api.github.com/repos/110789/Ayu-go/releases/latest");
        java.net.HttpURLConnection c = (java.net.HttpURLConnection) url.openConnection();
        c.setConnectTimeout(10000);
        c.setReadTimeout(15000);
        c.setRequestMethod("GET");
        c.setRequestProperty("Accept", "application/vnd.github+json");
        c.setRequestProperty("User-Agent", "Ayu-go");
        try {
            int code = c.getResponseCode();
            if (code != 200) throw new Exception("GitHub 返回 " + code);
            try (java.io.InputStream in = c.getInputStream();
                 java.io.ByteArrayOutputStream out = new java.io.ByteArrayOutputStream()) {
                byte[] buf = new byte[4096];
                int n;
                long total = 0;
                while ((n = in.read(buf)) > 0) {
                    total += n;
                    if (total > (1 << 20)) throw new Exception("GitHub 返回过大");
                    out.write(buf, 0, n);
                }
                return new org.json.JSONObject(out.toString("UTF-8"));
            }
        } finally {
            c.disconnect();
        }
    }

    private String currentAppVersion() {
        try {
            String v = getPackageManager().getPackageInfo(getPackageName(), 0).versionName;
            return v == null ? "" : v;
        } catch (Exception e) {
            return "";
        }
    }

    /** 版本号比较：tag 是否比 cur 新（点分数字逐段比；后缀如 -beta 先去掉；段数不同按 0 补齐）。 */
    private static boolean isNewerVersion(String tag, String cur) {
        String[] a = tag.split("-")[0].split("\\.");
        String[] b = cur.split("-")[0].split("\\.");
        int n = Math.max(a.length, b.length);
        for (int i = 0; i < n; i++) {
            int x = i < a.length ? parseVersionPart(a[i]) : 0;
            int y = i < b.length ? parseVersionPart(b[i]) : 0;
            if (x != y) return x > y;
        }
        return false;
    }

    private static int parseVersionPart(String s) {
        try { return Integer.parseInt(s); } catch (Exception e) { return 0; }
    }

    private void openExternal(String url) {
        try {
            startActivity(new Intent(Intent.ACTION_VIEW, android.net.Uri.parse(url)));
        } catch (Exception e) {
            toast("打不开浏览器：" + e.getMessage());
        }
    }

    /** 配置导出与导入弹窗（1.0.180）：标题 + 灰色说明 + 右下蓝色
     *  文字按钮（取消 / 导出 / 导入），与全能影视备份弹窗同一套。 */
    private void showExportImportDialog() {
        AlertDialog d = new AlertDialog.Builder(this)
                .setTitle("配置导出与导入")
                .setMessage("导出把服务、任务和设置存成一个文件；导入从配置文件恢复。")
                .setNegativeButton("取消", null)
                .setNeutralButton("导出", (dlg, which) -> launchExportConfig())
                .setPositiveButton("导入", (dlg, which) -> launchImportConfig())
                .create();
        UiHelper.showSolidDialog(d);
    }

    /** 弹窗里用的小按钮（bg_chip 底，48dp 高，复用 smallButton 的样式，不另造）。 */
    private Button chipButton(String text, View.OnClickListener onClick) {
        Button b = baseChipButton(text, R.color.brand_blue, 10, onClick);
        android.widget.LinearLayout.LayoutParams lp =
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.WRAP_CONTENT, dp(48));
        lp.setMargins(dp(6), 0, 0, 0);
        b.setLayoutParams(lp);
        return b;
    }

    // ---------- 导出配置（1.0.156 新增） ----------

    /** 打开系统保存选择器，让用户挑导出位置与文件名。
     *  默认文件名带时间戳（ayu-YYYYMMDD-HHmmss.json，与旧备份同格式），
     *  免得反复导出盖掉上一份；用户可在选择器里改名。
     *  ACTION_CREATE_DOCUMENT 不用额外权限（系统选择器给临时写权限），
     *  选完在 onActivityResult 里处理。 */
    private void launchExportConfig() {
        DaemonClient c = client;
        if (c == null) { toast("守护进程还没连上"); return; }
        String fileName = "ayu-" + new java.text.SimpleDateFormat(
                "yyyyMMdd-HHmmss", java.util.Locale.US).format(new java.util.Date()) + ".json";
        Intent intent = new Intent(Intent.ACTION_CREATE_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        intent.setType("application/json");
        intent.putExtra(Intent.EXTRA_TITLE, fileName);
        try {
            startActivityForResult(intent, EXPORT_CONFIG_REQ);
        } catch (Exception e) {
            toast("打不开保存选择器");
        }
    }

    /** 问守护进程要当前正在跑的配置（config.export，live 快照），
     *  写进用户在保存选择器里挑的 URI（"wt" 先截断，覆盖旧文件时不留尾巴）。
     *  写完 toast 成功/失败。 */
    private void doExportConfig(android.net.Uri uri) {
        DaemonClient c = client;
        if (c == null) { toast("守护进程还没连上"); return; }
        new Thread(() -> {
            try {
                org.json.JSONObject resp = c.cmdFull("config.export", null);
                org.json.JSONObject cfg = resp.optJSONObject("data");
                if (cfg == null) throw new Exception("守护进程没有返回配置");
                try (java.io.OutputStream out = getContentResolver().openOutputStream(uri, "wt")) {
                    if (out == null) throw new Exception("打不开保存位置");
                    out.write(cfg.toString(2).getBytes("UTF-8"));
                }
                UiHelper.runOnUiSafe(this, () -> toast("已导出配置"));
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> toast("导出失败：" + e.getMessage()));
            }
        }).start();
    }

    // ---------- 导入配置（1.0.153 起合进“配置导出与导入”弹窗） ----------

    /** 打开系统文件选择器，让用户挑一份 .json 配置文件。ACTION_OPEN_DOCUMENT
     *  不用额外权限（系统选择器给临时读权限），选完在 onActivityResult 里处理。 */
    private void launchImportConfig() {
        DaemonClient c = client;
        if (c == null) { toast("守护进程还没连上"); return; }
        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        intent.setType("application/json");
        intent.putExtra(Intent.EXTRA_MIME_TYPES, new String[]{"application/json", "text/plain"});
        try {
            startActivityForResult(intent, IMPORT_CONFIG_REQ);
        } catch (Exception e) {
            toast("打不开文件选择器");
        }
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == UNKNOWN_APP_SOURCES_REQ) {
            // 在线更新（1.0.158）：从“安装未知应用”设置页回来；已允许就继续装，
            // 没开就取消这次更新（下次点更新会重新下载）。
            if (getPackageManager().canRequestPackageInstalls()
                    && pendingUpdateApk != null && pendingUpdateApk.exists()) {
                doInstallUpdate(pendingUpdateApk);
            } else {
                toast("没有允许安装未知应用，更新已取消");
            }
            pendingUpdateApk = null;
            return;
        }
        if (requestCode != IMPORT_CONFIG_REQ && requestCode != EXPORT_CONFIG_REQ) return;
        if (resultCode != RESULT_OK || data == null || data.getData() == null) return;
        final android.net.Uri uri = data.getData();
        if (requestCode == EXPORT_CONFIG_REQ) {
            doExportConfig(uri);
            return;
        }
        new Thread(() -> {
            String content;
            try {
                content = readTextFromUri(uri);
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> toast(e.getMessage()));
                return;
            }
            final JSONObject cfg;
            try {
                cfg = new JSONObject(content);
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> toast("这个文件不是合法的配置文件"));
                return;
            }
            final String fileName = displayNameOfUri(uri);
            UiHelper.runOnUiSafe(this, () -> confirmImportConfig(fileName, cfg));
        }).start();
    }

    /** 从 content:// URI 读全文（配置文件很小；超过 1MB 就拒绝——
     *  IPC 桥的 stdin 上限也是 1MB，再大守护进程也收不下）。
     *  失败抛带原因的异常，调用方原样 toast。 */
    private String readTextFromUri(android.net.Uri uri) throws Exception {
        try (java.io.InputStream in = getContentResolver().openInputStream(uri);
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
            Log.w(TAG, "读导入文件失败", e);
            throw new Exception("读不到这个文件");
        }
    }

    /** content:// URI 的显示文件名（OpenableColumns.DISPLAY_NAME）；
     *  查不到时用“这份配置”兜底。 */
    private String displayNameOfUri(android.net.Uri uri) {
        try (android.database.Cursor c = getContentResolver().query(uri,
                new String[]{android.provider.OpenableColumns.DISPLAY_NAME},
                null, null, null)) {
            if (c != null && c.moveToFirst()) {
                String name = c.getString(0);
                if (name != null && !name.isEmpty()) return name;
            }
        } catch (Exception e) {
            Log.w(TAG, "读导入文件名失败", e);
        }
        return "这份配置";
    }

    /** 导入确认：写明会覆盖当前配置。导入完刷新报告（配置可能变了）。
     *  与其它弹窗同走 UiHelper.showSolidDialog 实底。 */
    private void confirmImportConfig(String fileName, JSONObject cfg) {
        AlertDialog d = new AlertDialog.Builder(this)
                .setMessage("导入" + fileName + "会覆盖当前配置，确定导入吗？")
                .setPositiveButton("导入", (dlg, w) -> doImportConfig(cfg))
                .setNegativeButton("取消", null)
                .create();
        UiHelper.showSolidDialog(d);
    }

    /** 发给守护进程 config.import：守护进程先校验、再归一化（缺/旧的
     *  storage_layout/storage_dir 按当前 Root 补全）、替换 ayu.json 并重载；
     *  不合法时守护进程拒绝，当前配置不动（见 Go 侧 importConfig）。 */
    private void doImportConfig(JSONObject cfg) {
        DaemonClient c = client;
        if (c == null) { toast("守护进程还没连上"); return; }
        new Thread(() -> {
            try {
                c.cmdData("config.import", cfg);
                UiHelper.runOnUiSafe(this, () -> {
                    toast("已导入配置");
                    refreshReport(false);
                });
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> toast("失败：" + e.getMessage()));
            }
        }).start();
    }


    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
