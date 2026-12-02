package com.ayugo.manager;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.os.Bundle;
import android.animation.ObjectAnimator;
import android.view.Gravity;
import android.view.View;
import android.view.animation.OvershootInterpolator;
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
 * 所有管理走本机抽象套接字 IPC（DaemonClient），不经过网络、不开端口。
 * 守护进程由 App 以 root 身份拉起并接管同一份配置（见 DaemonManager）。
 */
public class MainActivity extends Activity {

    private static final String PREFS = "ayu_native";
    public static final String BOOT_BIN = "/data/local/tmp/Ayu-go";
    private static final String BOOT_SCRIPT = "/data/adb/service.d/ayu-go.sh";

    private volatile DaemonClient client;
    private String rootDir = "";
    private String lastConfigPath = "";
    private Models.Report report;
    private int currentTab; // 0 服务 1 任务 2 设置
    private int svcFilter = 1; // 0 全部 1 仅运行中 2 仅已停止（1.0.74 起默认只显示运行中的）

    private TextView pillRunningValue, pillStoppedValue, statusText;
    private TextView ksuStatusTitle, ksuStatusSub;
    // 1.0.122：状态卡两行带图标的副标题（B2 预览）——第一行 PID / 内存值（1.0.123 去掉“内存”二字防换行），第二行定时任务数。
    private View ksuStatusInfo, ksuStatusRow1;
    private TextView ksuStatusPid, ksuStatusMem, ksuStatusTasks;
    private View ksuStatusCard;
    private RingView statusRing;
    private LinearLayout pillRunning, pillStopped;
    // 1.0.72：圆环蓝弧的比例（运行数/总数），applyReport 里算、setKsuStatus 里画。
    private float statusRingFraction = 0f;
    // 1.0.101：设置页守护进程卡按设计稿拆成三行：右上状态徽标 + 管理目录 + 配置。
    private TextView settingsDaemonState, settingsRootValue, settingsConfigValue;
    private LinearLayout pageServices, pageTasks, pageSettings, statusBar;
    // 没重试按钮的提示 3 秒后自己关（1.0.54 起）：只留一个 Runnable 反复用，显示新提示先撤掉旧的定时。
    // 1.0.99：原来只关条不放回 + 钮，3 秒提示消失后 + 钮一直没了，要切页才回来；
    // 现在直接走 hideStatus()（它关条 + 按当前页放回 + 钮）。不能在这里直接写 fabAdd/currentTab，
    // 它们在类里声明在后面，字段初始化器里引用会报 illegal forward reference。
    private final Runnable hideStatusRunnable = () -> hideStatus();
    private LinearLayout servicesContainer, tasksContainer;
    private LinearLayout tabServices, tabTasks, tabSettings;
    private ImageView tabServicesIcon, tabTasksIcon, tabSettingsIcon;
    private TextView tabServicesLabel, tabTasksLabel, tabSettingsLabel;
    // 底栏选中项的玻璃块（1.0.61 起）：一块独立的 pill，切换时弹性滑到选中页签下面。
    private View tabIndicator;
    private ObjectAnimator tabIndicatorAnim; // J-P2-18：存着，起新动画前先取消旧的
    private FrameLayout navContainer;
    private Button btnStatusAction;
    private View fabAdd;
    // 1.0.113：FAB 显隐改回方向式（下滑隐藏、上滑显示）：下滚超过 4px 藏，
    // 上滚超过 4px 或回到顶部就显示；4px 以内算抖动，不动。
    // fabScrollHidden = 下滑后 FAB 应藏起来；最终显隐还要看页签（设置页不显示）
    // 与状态条（状态条在时不显示），见 updateFabVisibility()。
    private boolean fabScrollHidden = false;
    private boolean fabShown = true; // FAB 当前是不是显示着（动画状态，避免重复起动画）
    private EditText etInterval, etRootDir;
    private TextView tvNotifyHint;
    private Switch swAutostart;
    private Switch swDaemon;
    private boolean suppressDaemonSwitch = false;
    // 用户对守护进程的意图（开关的真实位置）：开=true、关=false。
    // bootstrap 进行中用户拨了关，成功回调看到它就不会再把开关推回开，
    // 而是把刚连上的守护进程直接退出。默认 true：启动时就要拉起守护进程。
    private boolean daemonWanted = true;
    private TextView autostartStatus;
    private boolean autostartBusy = false;
    private boolean suppressAutostartSwitch = false;
    private volatile boolean bootstrapping = false;
    // A7-P2-13：排队中的 bootstrap（in-flight 的 bootstrap 完成后用它再跑一次，
    // 免得 doSaveDir 末尾的 bootstrap(dir) 被 bootstrapping==true 静默吞掉）。
    // pendingBootstrapRoot 为 null 表示“用存下的目录”；新请求到来时覆盖旧的排队项，
    // 但 A8-P2-10 例外：空目录的排队请求不能覆盖已排队的显式目录请求。
    private volatile boolean pendingBootstrap = false;
    private volatile String pendingBootstrapRoot = null;
    private volatile boolean pendingBootstrapQuiet = false;
    private volatile boolean refreshRunning = false;
    private int refreshFailCount = 0; // J-P1-10：连续刷新失败计数
    // 1.0.66：当前展开操作按钮的服务 id（同一时间只展开一张卡）；null = 全部收起。
    // renderServices() 每次刷新重建视图，展开状态靠这个字段留住，不随刷新丢掉。
    private String expandedSvcId = null;
    // 1.0.69：主线程 Handler（开关拨动后延时发命令用；不能用开关自己的 postDelayed，
    // 列表重建时开关会被 detach、回调会被取消，命令就永远发不出去了）。
    private final android.os.Handler uiHandler = new android.os.Handler(android.os.Looper.getMainLooper());
    // 1.0.70：刷新被 refreshRunning 挡掉时记一笔，等本轮回来再补刷一次（B9）。
    private boolean pendingRefresh = false;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        // 1.0.70：主题切换会重建 Activity，恢复筛选与展开状态（B8）。
        if (savedInstanceState != null) {
            svcFilter = savedInstanceState.getInt("svcFilter", 1);
            // 1.0.114：两格是严格二态开关，没有“全部”态；旧存档里若是 0，钳到 1。
            if (svcFilter == 0) svcFilter = 1;
            expandedSvcId = savedInstanceState.getString("expandedSvcId");
            currentTab = savedInstanceState.getInt("currentTab", 0);
        }
        UiHelper.applyTheme(this);
        setContentView(R.layout.activity_main);
        UiHelper.setupEdgeToEdge(this);
        UiHelper.applyInsets(findViewById(R.id.root_layout));

        pillRunningValue = findViewById(R.id.pill_running_value);
        pillStoppedValue = findViewById(R.id.pill_stopped_value);
        ksuStatusTitle = findViewById(R.id.ksu_status_title);
        ksuStatusSub = findViewById(R.id.ksu_status_sub);
        ksuStatusInfo = findViewById(R.id.ksu_status_info);
        ksuStatusRow1 = findViewById(R.id.ksu_status_row1);
        ksuStatusPid = findViewById(R.id.ksu_status_pid);
        ksuStatusMem = findViewById(R.id.ksu_status_mem);
        ksuStatusTasks = findViewById(R.id.ksu_status_tasks);
        ksuStatusCard = findViewById(R.id.ksu_status_card);
        statusRing = findViewById(R.id.status_ring);
        pillRunning = findViewById(R.id.pill_running);
        pillStopped = findViewById(R.id.pill_stopped);
        settingsDaemonState = findViewById(R.id.settings_daemon_state);
        settingsRootValue = findViewById(R.id.settings_root_value);
        settingsConfigValue = findViewById(R.id.settings_config_value);
        statusText = findViewById(R.id.status_text);
        statusBar = findViewById(R.id.status_bar);
        pageServices = findViewById(R.id.page_services);
        pageTasks = findViewById(R.id.page_tasks);
        pageSettings = findViewById(R.id.page_settings);
        servicesContainer = findViewById(R.id.services_container);
        tasksContainer = findViewById(R.id.tasks_container);
        tabServices = findViewById(R.id.tab_services);
        tabTasks = findViewById(R.id.tab_tasks);
        tabSettings = findViewById(R.id.tab_settings);
        tabServicesIcon = findViewById(R.id.tab_services_icon);
        tabTasksIcon = findViewById(R.id.tab_tasks_icon);
        tabSettingsIcon = findViewById(R.id.tab_settings_icon);
        tabServicesLabel = findViewById(R.id.tab_services_label);
        tabTasksLabel = findViewById(R.id.tab_tasks_label);
        tabSettingsLabel = findViewById(R.id.tab_settings_label);
        tabIndicator = findViewById(R.id.tab_indicator);
        navContainer = findViewById(R.id.nav_container);
        // 布局完再按当前页签给指示块定尺寸和位置（量不到宽高时不硬来）。
        if (navContainer != null) navContainer.post(() -> placeTabIndicator(false));
        btnStatusAction = findViewById(R.id.btn_status_action);
        fabAdd = findViewById(R.id.fab_add);
        etInterval = findViewById(R.id.et_interval);
        etRootDir = findViewById(R.id.et_rootdir);
        tvNotifyHint = findViewById(R.id.tv_notify_hint);

        rootDir = prefs().getString("root_dir", "");
        etRootDir.setText(rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir);

        tabServices.setOnClickListener(v -> showTab(0));
        tabTasks.setOnClickListener(v -> showTab(1));
        tabSettings.setOnClickListener(v -> showTab(2));
        // 悬浮钮按当前页分流（1.0.52 起）：服务页加服务，任务页加任务，设置页不显示。
        if (fabAdd != null) {
            fabAdd.setOnClickListener(v -> {
                if (currentTab == 1) {
                    startActivity(new Intent(this, AddTaskActivity.class));
                } else {
                    startActivity(new Intent(this, AddServiceActivity.class));
                }
            });
        }
        // 1.0.113：FAB 显隐改回方向式（下滑隐藏、上滑显示）：整页共用一个 ScrollView，
        // 三页都在里面；设置页本来就不显示 FAB，滚动回调里直接跳过（onMainScroll 里判）。
        // minSdk 26，setOnScrollChangeListener（API 23+）不用再判版本。
        android.widget.ScrollView mainScroll = findViewById(R.id.main_scroll);
        if (mainScroll != null) {
            mainScroll.setOnScrollChangeListener((v, scrollX, scrollY, oldScrollX, oldScrollY) ->
                    onMainScroll(scrollY, oldScrollY));
        }
        pillRunning.setOnClickListener(v -> {
            showTab(0);
            // 1.0.114：严格二态开关——点“运行中”就只看运行中的，没有回到全部。
            svcFilter = 1;
            renderServices();
        });
        pillStopped.setOnClickListener(v -> {
            showTab(0);
            // 1.0.114：点“未运行”就只看已停止的，没有回到全部。
            svcFilter = 2;
            renderServices();
        });
        btnStatusAction.setOnClickListener(v -> bootstrap());
        findViewById(R.id.btn_probe_dir).setOnClickListener(v -> probeDir());
        // root 方式发通知要走这个包的通知权限（Android 13+）：没开就弹一次系统授权，
        // 拒绝了也不再追问，守护进程发通知失败只记日志。
        requestNotificationPermission();
        findViewById(R.id.btn_save_dir).setOnClickListener(v -> saveDir());
        findViewById(R.id.btn_reload).setOnClickListener(v -> runCmd("reload"));
        findViewById(R.id.btn_interval).setOnClickListener(v -> saveInterval());
        swDaemon = findViewById(R.id.sw_daemon);
        swDaemon.setLayerType(android.view.View.LAYER_TYPE_SOFTWARE, null); // 1.0.74：软件层，免得硬件层残帧拖影（和服务开关同款修法）
        swDaemon.setOnCheckedChangeListener((v, checked) -> {
            if (suppressDaemonSwitch) return;
            daemonWanted = checked;
            prefs().edit().putBoolean("daemon_wanted", checked).apply();
            // 1.0.74：拨动后拇指立即定在最终位置，不等它滑完（和服务开关同款修法）。
            swDaemon.jumpDrawablesToCurrentState();
            // 1.0.60：开关拨动不弹浮动提示（开关本身 + 设置页的状态文字已够说明）：
            // 开走静默 bootstrap（不弹“正在连接守护进程…”），关走 quitDaemon（里面也不弹了）。
            if (checked) bootstrap(null, true); else quitDaemon();
        });
        // 守护进程开关先按上次记住的状态显示，免得每次进软件都先关后开闪一下；
        // 真实状态仍由后台的 bootstrap 核对后纠正（和开机自启开关一个做法）。
        daemonWanted = prefs().getBoolean("daemon_wanted", true);
        suppressDaemonSwitch = true;
        swDaemon.setChecked(daemonWanted);
        suppressDaemonSwitch = false;
        swAutostart = findViewById(R.id.sw_autostart);
        swAutostart.setLayerType(android.view.View.LAYER_TYPE_SOFTWARE, null); // 1.0.74：软件层，免得硬件层残帧拖影（和服务开关同款修法）
        autostartStatus = findViewById(R.id.autostart_status);
        swAutostart.setOnCheckedChangeListener((v, checked) -> {
            if (suppressAutostartSwitch) return;
            setAutostart(checked);
        });
        // 开机自启开关先按上次记住的状态显示，免得每次进设置页都先关后开闪一下；
        // 真实状态仍由后台的 refreshAutostartState() 核对后纠正。
        boolean cachedAutostart = prefs().getBoolean("autostart_cached", false);
        suppressAutostartSwitch = true;
        swAutostart.setChecked(cachedAutostart);
        swAutostart.jumpDrawablesToCurrentState(); // 1.0.74：拇指定在最终位置，不和拨动动画叠出拖影
        suppressAutostartSwitch = false;
        if (cachedAutostart) {
            autostartStatus.setText("开机约 10 秒后自动拉起守护进程，服务随之启动");
        }

        showTab(currentTab);
        if (daemonWanted) {
            bootstrap();
        } else {
            // 开关留在关：不拉守护进程，直接显示“已退出”，别白白走一轮 su 拉起 + quit。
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
            bootstrap(null, true);
        }
        refreshNotifyHint();
    }

    @Override
    protected void onSaveInstanceState(android.os.Bundle outState) {
        super.onSaveInstanceState(outState);
        outState.putInt("svcFilter", svcFilter);
        outState.putInt("currentTab", currentTab);
        if (expandedSvcId != null) outState.putString("expandedSvcId", expandedSvcId);
    }

    @Override
    protected void onDestroy() {
        // 1.0.70：取消所有延时回调，Activity 销毁后不再对守护进程发命令、不重建已 detach 的视图（B5）。
        uiHandler.removeCallbacksAndMessages(null);
        if (statusBar != null) statusBar.removeCallbacks(hideStatusRunnable);
        if (fabAdd != null) fabAdd.animate().cancel(); // 1.0.101：FAB 滑入滑出动画别带到销毁后
        // A7-P2-18：底栏指示块动画也在销毁时取消（只取消 FAB 不够）。
        if (tabIndicatorAnim != null) tabIndicatorAnim.cancel();
        super.onDestroy();
    }

    private void showTab(int tab) {
        currentTab = tab;
        pageServices.setVisibility(tab == 0 ? View.VISIBLE : View.GONE);
        pageTasks.setVisibility(tab == 1 ? View.VISIBLE : View.GONE);
        pageSettings.setVisibility(tab == 2 ? View.VISIBLE : View.GONE);
        // 添加服务的悬浮钮在服务页和任务页显示，设置页隐藏（1.0.52 起）。
        // 1.0.99：状态条在时不把 + 钮放回来——原来切页就无条件 VISIBLE，粘住的带重试状态条
        // 会被 FAB 盖住（FAB 是 Button，默认 stateListAnimator 带 z 值，盖在 elevation 0 的条上面）。
        // 1.0.113：切页时 FAB 先显示（设置页不显示），方向状态清掉，
        // 显隐统一走 updateFabVisibility()。
        fabScrollHidden = false;
        updateFabVisibility();
        setTabStyle(tabServices, tabServicesIcon, tabServicesLabel, tab == 0);
        setTabStyle(tabTasks, tabTasksIcon, tabTasksLabel, tab == 1);
        setTabStyle(tabSettings, tabSettingsIcon, tabSettingsLabel, tab == 2);
        // 选中项的玻璃块弹性滑过去（1.0.61 起）。
        placeTabIndicator(true);
        if (tab == 2) {
            refreshAutostartState();
            refreshNotifyHint();
        } else if (client != null) {
            // 切页即刷新：没有定时轮询，看哪页就读哪页的最新状态。
            refreshReport(false);
        }
    }

    private void setTabStyle(LinearLayout tab, ImageView icon, TextView label, boolean selected) {
        // 1.0.61 起页签本身不再换背景：高亮由一块独立的玻璃指示块承担，负责弹性滑动。
        int c = selected ? getColor(R.color.tab_selected_text) : getColor(R.color.text_secondary);
        label.setTextColor(c);
        icon.setColorFilter(selected ? getColor(R.color.tab_selected_text) : getColor(R.color.text_muted));
    }

    /** 底栏选中项的玻璃块（1.0.61 起）：按选中页签定尺寸和位置。
     *  animate=true 时用 OvershootInterpolator 做弹性滑动（冲过去一点再回弹）；
     *  布局还没量出宽高时直接返回，等下一次 post 再定。 */
    private void placeTabIndicator(boolean animate) {
        if (tabIndicator == null || navContainer == null) return;
        LinearLayout target = currentTab == 0 ? tabServices
                : currentTab == 1 ? tabTasks : tabSettings;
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
        float x = dp(6) + target.getLeft();
        float y = dp(6) + target.getTop();
        if (!animate) {
            tabIndicator.setX(x);
            tabIndicator.setY(y);
            return;
        }
        if (tabIndicatorAnim != null) tabIndicatorAnim.cancel();
        tabIndicatorAnim = ObjectAnimator.ofFloat(tabIndicator, "x", tabIndicator.getX(), x);
        tabIndicatorAnim.setDuration(350);
        tabIndicatorAnim.setInterpolator(new OvershootInterpolator(1.6f));
        tabIndicatorAnim.start();
        tabIndicator.setY(y);
    }

    /** 状态卡标题直接写状态（参考 2.0.x 的 A 布局），不再用徽章；
     * 守护进程在跑时副标题是两行带图标（1.0.122 B2 预览）：第一行 PID / 内存值，
     * 第二行启用的定时任务数；没在跑时只显示一行纯文字副标题。
     * 右下角是大圆圈 + 里面的勾（1.0.49 起，按用户发的参考图），
     * 圆圈颜色和勾的字跟状态换。 */
    private void setKsuStatus(int state, String sub) {
        if (ksuStatusTitle == null) return;
        ksuStatusTitle.setText(state == 1 ? "Ayu 守护已就绪"
                : state == 0 ? "正在连接守护进程" : "守护进程未运行");
        ksuStatusSub.setText(sub);
        // 1.0.122：只在守护进程在跑时显示两行带图标的副标题，其余状态只显示纯文字副标题。
        if (ksuStatusSub != null) ksuStatusSub.setVisibility(state == 1 ? View.GONE : View.VISIBLE);
        if (ksuStatusInfo != null) ksuStatusInfo.setVisibility(state == 1 ? View.VISIBLE : View.GONE);
        // 在跑：卡片磨砂白；没在跑：卡片浅灰，一眼就是“没在跑”。
        if (ksuStatusCard != null) {
            ksuStatusCard.setBackgroundResource(state == 1
                    ? R.drawable.bg_glass_card : R.drawable.bg_status_card_off);
        }
        // 1.0.72：圆环只在守护进程在跑时画蓝弧和勾（弧长 = 运行数/总数，applyReport 里算好存在
        // statusRingFraction）；没在跑只画底圈。
        if (statusRing != null) {
            statusRing.setProgress(state == 1 ? statusRingFraction : 0f, state == 1);
        }
    }

    private void setDaemonSwitch(boolean on) {
        if (swDaemon == null) return;
        suppressDaemonSwitch = true;
        swDaemon.setChecked(on);
        suppressDaemonSwitch = false;
        // 1.0.74：后台把开关推回某个值时，拇指立即定在最终位置，不让它和用户的拨动动画叠出拖影。
        swDaemon.jumpDrawablesToCurrentState();
        // 开关状态记下来，下次进软件先按它显示，不用等后台 su 回来才从关翻到开
        //（和 1.0.25 开机自启开关的 autostart_cached 一个做法）。
        prefs().edit().putBoolean("daemon_wanted", on).apply();
    }

    /** 只改开关显示，不写 daemon_wanted 偏好（J-P1-1：bootstrap 偶发失败时用，
     *  用户的“想要开”意图不能因一次 su 超时/拉起超时就被翻成关）。 */
    private void setDaemonSwitchDisplay(boolean on) {
        if (swDaemon == null) return;
        suppressDaemonSwitch = true;
        swDaemon.setChecked(on);
        suppressDaemonSwitch = false;
        swDaemon.jumpDrawablesToCurrentState();
    }

    /** 1.0.101：设置页守护进程卡按设计稿拆成三行：右上状态徽标（运行中绿/已退出灰）
     *  + 管理目录 + 配置。空值显示“—”。 */
    private void setSettingsDaemon(boolean running, String root, String config) {
        if (settingsDaemonState != null) {
            settingsDaemonState.setText(running ? "运行中" : "已退出");
            settingsDaemonState.setBackgroundResource(running
                    ? R.drawable.bg_pill_running : R.drawable.bg_pill);
            settingsDaemonState.setTextColor(getColor(running
                    ? R.color.svc_tint_green : R.color.text_secondary));
        }
        if (settingsRootValue != null) {
            settingsRootValue.setText(root == null || root.isEmpty() ? "—" : root);
        }
        if (settingsConfigValue != null) {
            // 1.0.102：配置行只显示文件名（叫什么名字就显示什么），不用显示完整路径。
            settingsConfigValue.setText(fileNameOf(config));
        }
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
        if (currentTab == 2) {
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
        boolean want = currentTab != 2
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

    /** quiet=true 时不弹“正在连接守护进程…”：守护进程开关拨动时开关本身和设置页状态已够说明，
     *  不再多弹一条浮动提示。失败的提示（带重试按钮）不受影响，照常弹。 */
    private void bootstrap(String explicitRoot, boolean quiet) {
        // A7-P2-13：in-flight 的 bootstrap 正在跑时不再静默丢掉新请求，
        // 而是把它排队（后来者覆盖先排队的），in-flight 结束后在 finally 里再跑一次。
        if (bootstrapping) {
            // A8-P2-10：空目录请求不能覆盖已排队的显式目录请求，否则新守护
            // 进程会用旧目录启动、与开机脚本指向的新目录分叉（静默分叉）。
            if (explicitRoot == null && pendingBootstrapRoot != null) return;
            pendingBootstrap = true;
            pendingBootstrapRoot = explicitRoot;
            pendingBootstrapQuiet = quiet;
            return;
        }
        bootstrapping = true;
        btnStatusAction.setEnabled(false);
        if (!quiet) showStatus("正在连接守护进程…", false);
        new Thread(() -> {
            try {
                DaemonClient c = DaemonManager.ensureDaemon(MainActivity.this, explicitRoot);
                JSONObject rep = DaemonManager.lastReport != null
                        ? DaemonManager.lastReport : c.report();
                Models.Report parsed = Models.Report.from(rep);
                String migratedFrom = DaemonManager.lastMigrationFrom;
                String migrateNote = DaemonManager.lastMigrationNote;
                UiHelper.runOnUiSafe(this, () -> {
                    client = c;
                    rootDir = parsed.root;
                    prefs().edit().putString("root_dir", rootDir)
                            .putString("effective_root", parsed.root).apply();
                    if (!etRootDir.hasFocus()) etRootDir.setText(rootDir);
                    applyReport(parsed);
                    // 用户在连接过程中拨了关：applyReport 里已经显示了“已退出”状态条，别盖掉它。
                    if (daemonWanted) hideStatus();
                    // 启动时就预查一次开机自启状态，进设置页时开关已经是新的，不用等 su 回来。
                    refreshAutostartState();
                    if (migratedFrom != null) {
                        toast("已把服务和任务搬到 App 自带目录（"
                                + parsed.services.size() + " 个服务、"
                                + parsed.tasks.size() + " 个任务），旧目录原文件保留");
                    } else if (!migrateNote.isEmpty()) {
                        toast(migrateNote);
                    }
                });
            } catch (Exception e) {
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
                UiHelper.runOnUiSafe(this, () -> {
                    btnStatusAction.setEnabled(true);
                    if (pendingBootstrap) {
                        pendingBootstrap = false;
                        String queuedRoot = pendingBootstrapRoot;
                        boolean queuedQuiet = pendingBootstrapQuiet;
                        pendingBootstrapRoot = null;
                        bootstrap(queuedRoot, queuedQuiet);
                    }
                });
            }
        }).start();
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
                Models.Report rep = Models.Report.from(c.report());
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

    private void applyReport(Models.Report rep) {
        report = rep;
        int running = 0;
        for (Models.Svc s : rep.services) if (s.running) running++;
        pillRunningValue.setText(String.valueOf(running));
        pillStoppedValue.setText(String.valueOf(rep.services.size() - running));
        // 1.0.72：圆环蓝弧 = 运行数/总数。
        statusRingFraction = rep.services.isEmpty() ? 0f : (float) running / rep.services.size();
        // 用户正在输入监督间隔时不回填，不然刚输的数字会被定时刷新重置
        if (!etInterval.hasFocus()) etInterval.setText(String.valueOf(rep.checkSec));
        lastConfigPath = rep.configPath;
        if (!daemonWanted) {
            // 用户在连接过程中就把开关拨到关了：刚连上的守护进程直接退出，开关保持关。
            // 刷新（refreshReport）也会走到这里，逻辑一样：不要无条件把开关推回开。
            DaemonClient c = client;
            client = null;
            setDaemonSwitch(false);
            setKsuStatus(2, "守护进程已退出");
            setSettingsDaemon(false, rep.root, lastConfigPath);
            showStatus("守护进程已退出，打开设置页的守护进程开关可以重新拉起。", false);
            if (c != null) {
                new Thread(() -> {
                    // 执行前复核：用户拨关后又立刻拨回开、bootstrap 已重连时，
                    // 这条旧 quit 不能杀掉刚拉起的守护进程。
                    if (daemonWanted || client != null) return;
                    // A8-P2-8：quit 失败不能当成已退出——ping 核实一次。
                    // 还活着：开关推回开（守护进程实际还在跑）、提示重试；
                    // 下次回前台时 onResume 会静默重连（A8-P2-7）。
                    // 结构限制：上面已同步把界面清成“已退出”，这条失败路
                    // 径只能靠 toast 纠正，不能把“已退出”再无声改回去。
                    boolean dead = false;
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
        } else {
            // 1.0.122：副标题两行带图标（B2 预览）——第一行 PID / 内存值，第二行启用的定时任务数；
            // 1.0.123：第一行去掉“内存”二字（内存条图标已表意），真机上原先“内存 9.6 MB”会换行、MB 掉到第二行。
            // 旧前缀文案已删。读不到 PID（老守护进程还没替换）时只隐藏第一行，不显示 0。
            setKsuStatus(1, "");
            int enabledTasks = 0;
            for (Models.Task t : rep.tasks) if (t.enabled) enabledTasks++;
            if (ksuStatusPid != null) ksuStatusPid.setText("PID " + rep.daemonPid);
            if (ksuStatusMem != null) ksuStatusMem.setText(Models.fmtMem(rep.daemonMemKb));
            if (ksuStatusTasks != null) ksuStatusTasks.setText("定时任务 " + enabledTasks + " 个在运行");
            if (ksuStatusRow1 != null) ksuStatusRow1.setVisibility(rep.daemonPid > 0 ? View.VISIBLE : View.GONE);
            setDaemonSwitch(true);
            setSettingsDaemon(true, rep.root, rep.configPath);
        }
        renderServices();
        renderTasks();
        // 1.0.70：上一轮刷新被挡掉过，补刷一次（B9）。
        if (pendingRefresh) {
            pendingRefresh = false;
            refreshReport(false);
        }
    }

    // ---------- 服务卡片 ----------

    private void renderServices() {
        renderServices(false);
    }

    private void renderServices(boolean isHeal) {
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
            card.setPadding(dp(20), dp(14), dp(20), dp(14));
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
                if (report != null) renderServices(true);
            });
        }
    }

    /** 服务条目（1.0.67 起按用户发的 v2 图）：
     *  全部服务共用一张大卡，行与行之间用细线分开；每行第一行是圆点 + 名字 +
     *  守护/自启蓝标签 + 右边开关（无展开箭头，点本行展开），第二行是 PID · 内存 · 运行；
     *  已放弃重启红字常显；展开后才显示五个操作按钮。 */
    /** 卡片里的细分隔线（1.0.53 起服务卡用，1.0.54 起任务卡也用）：1dp 高，上面留 12dp 间距。 */
    private View thinDivider() {
        View div = new View(this);
        div.setBackgroundColor(getColor(R.color.divider));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(1));
        lp.setMargins(0, dp(12), 0, 0);
        div.setLayoutParams(lp);
        return div;
    }


    /** 服务卡名字后面的蓝标签（1.0.66，按用户发的图）：浅蓝底 + 蓝字，只在开启时显示。 */
    private TextView svcTag(String text) {
        TextView c = new TextView(this);
        c.setText(text);
        c.setTextSize(13);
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

    /** 服务行最前面的图标（1.0.74 起，方案 A）：44dp 圆角图标 + 右下角 13dp 状态小点
     *  （小点带一圈卡片底色的描边，和图标底分开）；停了的服务图标变灰 + 灰点。
     *  图标是 "none" 时退回原来的 12dp 圆点；"letter" 时圆角底里放服务名首字母。 */
    private View svcIconView(Models.Svc s) {
        String icon = SvcIcon.resolve(s);
        // A6-P2-7：存量未知图标（手改配置、跨版本删图标后读到的旧值）
        // drawable() 返回 0，setImageResource(0) 会把图清掉、只剩一块
        // 空色块——回退到首字母分支，至少有个图案。
        if (!"none".equals(icon) && !"letter".equals(icon) && SvcIcon.drawable(icon) == 0) {
            icon = "letter";
        }
        if ("none".equals(icon)) {
            View dot = new View(this);
            dot.setBackgroundResource(s.running ? R.drawable.bg_dot_green : R.drawable.bg_dot_gray);
            LinearLayout.LayoutParams dotp = new LinearLayout.LayoutParams(dp(12), dp(12));
            dotp.setMargins(0, 0, dp(10), 0);
            dot.setLayoutParams(dotp);
            return dot;
        }
        android.widget.FrameLayout wrap = new android.widget.FrameLayout(this);
        LinearLayout.LayoutParams wp = new LinearLayout.LayoutParams(dp(44), dp(44));
        wp.setMargins(0, 0, dp(12), 0);
        wrap.setLayoutParams(wp);
        android.graphics.drawable.GradientDrawable bg = new android.graphics.drawable.GradientDrawable();
        bg.setCornerRadius(dp(13));
        if ("letter".equals(icon)) {
            bg.setColor(s.running ? SvcIcon.letterColor(this, s) : getColor(R.color.dot_stopped));
        } else {
            bg.setColor(s.running ? getColor(SvcIcon.bgRes(icon)) : getColor(R.color.svc_icon_stopped_bg));
        }
        wrap.setBackground(bg);
        if ("letter".equals(icon)) {
            TextView tv = new TextView(this);
            tv.setText(SvcIcon.letter(s));
            tv.setTextSize(20);
            tv.setTypeface(null, android.graphics.Typeface.BOLD);
            tv.setTextColor(0xffffffff);
            tv.setGravity(Gravity.CENTER);
            android.widget.FrameLayout.LayoutParams tp = new android.widget.FrameLayout.LayoutParams(
                    android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                    android.widget.FrameLayout.LayoutParams.MATCH_PARENT);
            tv.setLayoutParams(tp);
            wrap.addView(tv);
        } else {
            ImageView iv = new ImageView(this);
            iv.setImageResource(SvcIcon.drawable(icon));
            iv.setColorFilter(s.running ? getColor(SvcIcon.tintRes(icon)) : getColor(R.color.dot_stopped),
                    android.graphics.PorterDuff.Mode.SRC_IN);
            int pad = dp(9);
            iv.setPadding(pad, pad, pad, pad);
            android.widget.FrameLayout.LayoutParams ip = new android.widget.FrameLayout.LayoutParams(
                    android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                    android.widget.FrameLayout.LayoutParams.MATCH_PARENT);
            iv.setLayoutParams(ip);
            wrap.addView(iv);
        }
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
        wrap.addView(badge);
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
        // 点本行展开/收起操作按钮；开关和五个按钮自己会吃掉点击，不会误触展开。
        sec.setClickable(true);
        sec.setOnClickListener(v -> {
            expandedSvcId = s.id.equals(expandedSvcId) ? null : s.id;
            renderServices();
        });

        // 第一行（1.0.74 起方案 A）：图标（圆角 + 右下角状态小点）+ 名字 + 守护/自启蓝标签 + 右边开关。
        // 标签只在开启时显示（守护 = restart 崩溃守护，自启 = auto 开机自启）；不加展开箭头，点卡片本身展开。
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setLayoutParams(new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT));
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.addView(svcIconView(s));
        TextView name = new TextView(this);
        name.setText(s.name);
        name.setTextSize(19);
        name.setTypeface(null, android.graphics.Typeface.BOLD);
        name.setTextColor(getColor(R.color.text_primary));
        row.addView(name);
        if (s.restart) row.addView(svcTag("守护"));
        if (s.auto) row.addView(svcTag("自启"));
        View spacer = new View(this);
        LinearLayout.LayoutParams spacerp = new LinearLayout.LayoutParams(0,
                LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
        spacer.setLayoutParams(spacerp);
        row.addView(spacer);
        Switch sw = new Switch(this);
        sw.setThumbResource(R.drawable.switch_thumb);
        sw.setTrackResource(R.drawable.switch_track);
        sw.setChecked(s.running);
        sw.jumpDrawablesToCurrentState(); // 1.0.69：新造的开关直接定在最终位置，不滑过去
        sw.setLayerType(android.view.View.LAYER_TYPE_SOFTWARE, null); // 1.0.70：软件层，避免硬件层残帧拖影
        sw.setOnCheckedChangeListener((buttonView, isChecked) -> {
            // 1.0.70：拨动立即禁用（与任务开关一致，防连点）；拇指立即定在最终位置
            //（jumpDrawablesToCurrentState 会结束 Switch 内部的拇指动画），不等它滑完；
            // 命令仍等 300ms 再发（用 uiHandler 延时，列表重建时开关会被 detach、
            // 开关自己的 postDelayed 回调会被取消），列表重建时开关已不在滑动中。
            sw.setEnabled(false);
            buttonView.jumpDrawablesToCurrentState();
            if (isChecked && !s.running) {
                uiHandler.postDelayed(() -> {
                    if (isSvcStateNow(s.id, true)) { sw.setEnabled(true); return; }
                    runCmd("start", () -> sw.setEnabled(true), s.id);
                }, 300);
            } else if (!isChecked && s.running) {
                uiHandler.postDelayed(() -> {
                    if (isSvcStateNow(s.id, false)) { sw.setEnabled(true); return; }
                    runCmd("stop", () -> sw.setEnabled(true), s.id);
                }, 300);
            } else {
                sw.setEnabled(true);
            }
        });
        row.addView(sw);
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
        } else if (!s.lastExit.isEmpty()) {
            m.append("上次退出：").append(s.lastExit);
        }
        if (s.restarts > 0 && m.length() > 0) m.append(" · 重启 ").append(s.restarts).append(" 次");
        if (m.length() > 0) {
            TextView meta = new TextView(this);
            meta.setText(m.toString());
            meta.setTextSize(12.5f);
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
            giveUp.setTextSize(12.5f);
            giveUp.setTextColor(getColor(R.color.danger));
            LinearLayout.LayoutParams gp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            gp.setMargins(0, dp(6), 0, 0);
            giveUp.setLayoutParams(gp);
            sec.addView(giveUp);
        }

        // 操作按钮（1.0.66）：默认收起，只有展开的卡片才显示，前面加一条细分隔线。
        // 点卡片切换展开；开关拨动不触发展开。收起时直接返回，已放弃重启红字仍在上面常显。
        if (expandedSvcId == null || !expandedSvcId.equals(s.id)) return sec;
        sec.addView(thinDivider());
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

    // ---------- 任务卡片 ----------

    private void renderTasks() {
        tasksContainer.removeAllViews();
        if (report == null || report.tasks.isEmpty()) {
            tasksContainer.addView(simpleText("暂无定时任务"));
            return;
        }
        // 1.0.46：每个任务自己一张卡，卡与卡之间留空，和服务卡片一样。
        boolean first = true;
        for (Models.Task t : report.tasks) {
            LinearLayout card = new LinearLayout(this);
            card.setOrientation(LinearLayout.VERTICAL);
            card.setBackgroundResource(R.drawable.bg_glass_card);
            card.setElevation(0f);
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

    /** 任务条目（Miuix：大卡里的一行）：图标 + 名字 + 开关；触发信息单独一行顶满宽；
     * 按钮一行四个等分（1.0.54 起，紧凑版）：运行叫“运行”不叫“立即运行”，四个两字钮一样宽。 */
    private LinearLayout taskSection(Models.Task t) {
        LinearLayout sec = new LinearLayout(this);
        sec.setOrientation(LinearLayout.VERTICAL);
        sec.setPadding(0, dp(12), 0, dp(12));

        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(Gravity.CENTER_VERTICAL);
        ImageView icon = new ImageView(this);
        icon.setImageResource(R.drawable.ic_clock);
        icon.setBackgroundResource(R.drawable.bg_icon_square);
        icon.setPadding(dp(11), dp(11), dp(11), dp(11));
        LinearLayout.LayoutParams ip = new LinearLayout.LayoutParams(dp(44), dp(44));
        icon.setLayoutParams(ip);
        row.addView(icon);
        TextView name = new TextView(this);
        name.setText(t.name);
        name.setTextSize(17);
        name.setTypeface(null, android.graphics.Typeface.BOLD);
        name.setTextColor(getColor(R.color.text_primary));
        LinearLayout.LayoutParams np = new LinearLayout.LayoutParams(0,
                LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
        np.setMargins(dp(12), 0, dp(12), 0);
        name.setLayoutParams(np);
        row.addView(name);
        Switch sw = new Switch(this);
        // 1.0.60：补上绿底/白圆点 drawable，不然走系统默认样式，拇指是黑的、轨道是灰的。
        sw.setThumbResource(R.drawable.switch_thumb);
        sw.setTrackResource(R.drawable.switch_track);
        sw.setChecked(t.enabled);
        sw.jumpDrawablesToCurrentState(); // 1.0.69：新造的开关直接定在最终位置，不滑过去
        sw.setLayerType(android.view.View.LAYER_TYPE_SOFTWARE, null); // 1.0.70：软件层，避免硬件层残帧拖影
        sw.setOnCheckedChangeListener((v, checked) -> {
            sw.setEnabled(false);
            v.jumpDrawablesToCurrentState(); // 1.0.70：拇指定在最终位置，不等它滑完
            // 1.0.69：等拇指滑完（约 250ms）再发命令，不然列表立刻重建、开关在滑动中途被销毁，拇指拖影。
            // 命令完成后立即恢复开关可用（只靠刷新重建卡片的话，刷新失败开关会一直禁用）
            uiHandler.postDelayed(() -> {
                if (isTaskEnabledNow(t.id, checked)) { sw.setEnabled(true); return; }
                runCmd(checked ? "task.on" : "task.off", () -> sw.setEnabled(true), t.id);
            }, 300);
        });
        row.addView(sw);
        sec.addView(row);

        TextView meta = new TextView(this);
        meta.setText("触发：" + (t.text == null || t.text.isEmpty() ? t.trigger : t.text)
                + " · 上次：" + Models.fmtTime(t.lastUnix)
                + " · 结果 rc=" + (t.lastUnix > 0 ? t.lastRc : "-")
                + (t.running ? " · 正在运行" : ""));
        meta.setTextSize(12.5f);
        meta.setTextColor(getColor(R.color.text_secondary));
        meta.setLineSpacing(0, 1.4f);
        LinearLayout.LayoutParams mp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        mp.setMargins(dp(56), dp(8), 0, 0);
        meta.setLayoutParams(mp);
        sec.addView(meta);

        // 按钮一行四个等分（1.0.54 起，紧凑版）：运行/日志/编辑/删除，中间一道分隔线。
        sec.addView(thinDivider());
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
        return Math.round(v * getResources().getDisplayMetrics().density);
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

    // ---------- 小部件 ----------


    private TextView simpleText(String s) {
        TextView tv = new TextView(this);
        tv.setText(s);
        tv.setTextSize(13);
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
        Button b = new Button(this);
        b.setText(text);
        b.setTextSize(12);
        b.setSingleLine(true);
        b.setEllipsize(android.text.TextUtils.TruncateAt.END);
        b.setTextColor(getColor(R.color.text_primary));
        b.setBackgroundResource(R.drawable.bg_chip);
        b.setStateListAnimator(null);
        b.setElevation(0f);
        b.setPadding(dp(8), 0, dp(8), 0);
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(0,
                dp(48), 1f);
        lp.setMargins(0, 0, dp(12), 0);
        b.setLayoutParams(lp);
        b.setOnClickListener(onClick);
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
        it.putExtra("name", s.name);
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
                } else if (android.os.Build.VERSION.SDK_INT >= 26) {
                    android.app.NotificationChannel ch = nm.getNotificationChannel("ayu_alert");
                    if (ch != null && ch.getImportance() == android.app.NotificationManager.IMPORTANCE_NONE) {
                        disabled = true;
                    }
                }
            }
        } catch (Exception ignored) {}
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
        requestPermissions(new String[]{android.Manifest.permission.POST_NOTIFICATIONS}, 1001);
    }

    private void runCmd(String cmd, String... args) {
        runCmd(cmd, null, args);
    }

    /** after：命令完成（无论成败）后在主线程跑一次，如恢复被禁用的开关。 */
    private void runCmd(String cmd, Runnable after, String... args) {
        DaemonClient c = client;
        if (c == null) {
            toast("守护进程还没连上");
            if (after != null) after.run();
            return;
        }
        new Thread(() -> {
            try {
                // A8-P1-3：restart 同步最坏要 17 秒以上，走 60 秒超时；
                // 其他命令仍走默认 15 秒，别全局抬高。
                String msg = "restart".equals(cmd)
                        ? c.cmdTimeout(cmd, DaemonClient.RESTART_TIMEOUT_SEC, args)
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
            }
        }).start();
    }

    private void confirmDeleteService(Models.Svc s) {
        confirmDelete("确定删除服务「" + s.name + "」的登记吗？（只删登记，不动文件）",
                () -> runCmd("svc.del", s.id));
    }

    private void confirmDeleteTask(Models.Task t) {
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
        UiHelper.blurBehind(this, d);
        // 1.0.61：弹窗本身也用玻璃底（圆角 28dp），背后仍是 blurBehind 的真模糊。
        if (d.getWindow() != null) d.getWindow().setBackgroundDrawableResource(R.drawable.bg_glass_dialog);
        d.show();
    }

    private void probeDir() {
        new Thread(() -> {
            String found = DaemonManager.probeRoot(this);
            UiHelper.runOnUiSafe(this, () -> {
                if (found == null || found.isEmpty()) {
                    toast("没找到旧的配置目录，请手动填");
                } else {
                    etRootDir.setText(found);
                    toast("已填入：" + found);
                }
            });
        }).start();
    }

    private void saveDir() {
        String dir = etRootDir.getText().toString().trim();
        if (dir.isEmpty() || !dir.startsWith("/")) {
            toast("请填写绝对目录，比如 /data/local/tmp/My files");
            return;
        }
        // A6-P2-9：目录名里的控制字符（换行/制表符等）既没被手拼 JSON
        // 转义、写出的 .last-dir 文件会是非法 JSON，开机自启静默失效；
        // 这里直接拒绝，seedBootSelection 再用 JSONObject 生成，双保险。
        for (int i = 0; i < dir.length(); i++) {
            if (Character.isISOControl(dir.charAt(i))) {
                toast("目录名不能含控制字符");
                return;
            }
        }
        // "/" 与只有一级的目录不接受：根目录可写时守护进程会在 / 写 ayu.json、
        // 日志与运行状态；配置目录至少要两级。
        String norm = dir;
        while (norm.length() > 1 && norm.endsWith("/")) norm = norm.substring(0, norm.length() - 1);
        int depth = 0;
        for (String part : norm.split("/")) if (!part.isEmpty()) depth++;
        if (depth < 2) {
            toast("配置目录至少要两级，比如 /data/local/tmp/Ayu-go-app");
            return;
        }
        if (norm.equals(DaemonManager.stripSlash(rootDir))) {
            toast("已经是这个目录了");
            return;
        }
        showStatus("正在检查 " + dir + "…", false);
        new Thread(() -> {
            try {
                // 先校验目标目录再动旧守护进程：不存在、不可写时直接提示，不动旧守护进程。
                boolean exists = DaemonManager.runSu("test -d " + DaemonManager.shellQuote(dir) + " && echo OK", 5) != null;
                boolean writable = exists && DaemonManager.runSu("test -w " + DaemonManager.shellQuote(dir) + " && echo OK", 5) != null;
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
                                .setMessage("目录 " + dir + " 不存在，是否新建并切换过去？（新建后是空配置，原来的服务要重新添加）")
                                .setPositiveButton("新建并切换", (dlg, w) -> doSaveDir(dir))
                                .setNegativeButton("取消", null)
                                .create();
                        UiHelper.blurBehind(MainActivity.this, d);
                        if (d.getWindow() != null) d.getWindow().setBackgroundDrawableResource(R.drawable.bg_glass_dialog);
                        d.show();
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
                if (leftover != null && !DaemonManager.killDaemonAndWait(leftover, curRoot)) {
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

    private String bootScriptText(String root) {
        return "#!/system/bin/sh\n"
                + "(\n"
                + "until [ \"$(getprop sys.boot_completed)\" = \"1\" ]; do sleep 2; done\n"
                + "sleep 10\n"
                + "BIN=" + DaemonManager.shellQuote(BOOT_BIN) + "\n"
                + "if [ -f \"$BIN.last-dir.0.json\" ]; then\n"
                + "  \"$BIN\" daemon >/dev/null 2>&1\n"
                + "else\n"
                + "  \"$BIN\" --dir "
                + DaemonManager.shellQuote(root) + " daemon >/dev/null 2>&1\n"
                + "fi\n"
                + ") >/dev/null 2>&1 &\n"
                + "exit 0\n";
    }

    // 把“记住的目录”写到开机二进制旁边（守护进程自己的机制：<二进制>.last-dir.0.json），
    // 开机时不带 --dir 也能自动找到目录。文件须 root 所有、0600，守护进程才会认。
    // A6-P2-9：用 JSONObject 生成，天然转义控制字符——手拼 JSON 只转义
    // 了 \ 与 "，目录名里的换行会把文件写成非法 JSON，开机自启静默失效。
    private boolean seedBootSelection(String root) {
        String json;
        try {
            json = new JSONObject().put("root", root).toString();
        } catch (Exception e) {
            return false;
        }
        String sel = BOOT_BIN + ".last-dir.0.json";
        return DaemonManager.runSu("printf '%s' " + DaemonManager.shellQuote(json)
                + " > " + DaemonManager.shellQuote(sel)
                + " && chmod 600 " + DaemonManager.shellQuote(sel), 5) != null
                && DaemonManager.runSu("test -f " + DaemonManager.shellQuote(sel) + " && echo OK", 5) != null;
    }

    private boolean writeBootScript(String root) {
        try {
            java.io.File tmp = new java.io.File(getCacheDir(), "ayu-go.sh");
            try (java.io.FileOutputStream fos = new java.io.FileOutputStream(tmp)) {
                fos.write(bootScriptText(root).getBytes("UTF-8"));
            }
            return DaemonManager.runSu("mkdir -p /data/adb/service.d && cp "
                    + DaemonManager.shellQuote(tmp.getAbsolutePath()) + " " + BOOT_SCRIPT
                    + " && chmod 755 " + BOOT_SCRIPT, 10) != null
                    && DaemonManager.runSu("test -x " + BOOT_SCRIPT + " && echo OK", 5) != null;
        } catch (Exception e) {
            return false;
        }
    }

    private void refreshAutostartState() {
        // 正在改开关时别用一轮旧读数把它推回去：等 setAutostart 自己把开关拨到最终位置。
        if (autostartBusy) return;
        new Thread(() -> {
            String out = DaemonManager.runSu(
                    "test -x " + BOOT_SCRIPT + " && echo SCRIPT=1 || echo SCRIPT=0; "
                    + "test -x " + BOOT_BIN + " && echo BIN=1 || echo BIN=0", 10);
            // su 没返回是未知状态，不是“没开”：不动开关，也不把缓存写成 false。
            if (out == null) return;
            boolean script = out.contains("SCRIPT=1");
            boolean bin = out.contains("BIN=1");
            UiHelper.runOnUiSafe(this, () -> {
                prefs().edit().putBoolean("autostart_cached", script).apply();
                suppressAutostartSwitch = true;
                swAutostart.setChecked(script);
                swAutostart.jumpDrawablesToCurrentState(); // 1.0.74：拇指定在最终位置，不和拨动动画叠出拖影
                suppressAutostartSwitch = false;
                autostartStatus.setText(script
                        ? (bin ? "开机约 10 秒后自动拉起守护进程，服务随之启动"
                               : "脚本在，但二进制不见了，关掉再打开一次开关可以修复。")
                        : "未开启：重启手机后要手动打开 App，守护进程才会起来。");
            });
        }).start();
    }

    private void setAutostart(boolean enable) {
        if (autostartBusy) {
            // 正在操作中，这次拨动不算：把开关拨回原值，别让它停在新位置误导人。
            suppressAutostartSwitch = true;
            swAutostart.setChecked(!enable);
            swAutostart.jumpDrawablesToCurrentState(); // 1.0.74：拇指定在最终位置，不和拨动动画叠出拖影
            suppressAutostartSwitch = false;
            return;
        }
        autostartBusy = true;
        swAutostart.setEnabled(false);
        // 1.0.74：禁用前先把拇指定在最终位置，不然禁用那一刻拇指停在半路、灰着显示成拖影。
        swAutostart.jumpDrawablesToCurrentState();
        autostartStatus.setText(enable ? "正在写入开机脚本…" : "正在删除开机脚本…");
        new Thread(() -> {
            try {
                // 没给 root 时不弹窗、不提示：开关悄悄弹回去就行，提示只在第一次进软件时出现一次。
                if (!DaemonManager.hasRoot()) {
                    UiHelper.runOnUiSafe(this, () -> {
                        suppressAutostartSwitch = true;
                        swAutostart.setChecked(!enable);
                        swAutostart.jumpDrawablesToCurrentState(); // 1.0.74：拇指定在最终位置，不和拨动动画叠出拖影
                        suppressAutostartSwitch = false;
                        autostartStatus.setText(enable
                                ? "未开启：重启手机后要手动打开 App，守护进程才会起来。"
                                : "开机约 10 秒后自动拉起守护进程，服务随之启动");
                    });
                    return;
                }
                if (enable) {
                    String bin = DaemonManager.extractBinary(this);
                    if (bin == null) throw new Exception("内嵌的 Ayu-go 解不出来，请重装 App");
                    if (DaemonManager.runSu("cp " + DaemonManager.shellQuote(bin) + " " + BOOT_BIN
                            + " && chmod 755 " + BOOT_BIN, 10) == null) {
                        throw new Exception("二进制放不进去，请确认已给 App root 权限");
                    }
                    String verOut = DaemonManager.runSu(DaemonManager.shellQuote(BOOT_BIN) + " version", 5);
                    if (verOut == null || !verOut.contains("Ayu-go " + DaemonManager.VERSION)) {
                        throw new Exception("放进去的二进制跑不起来或版本不对");
                    }
                    String root = rootDir.isEmpty() ? DaemonManager.FIXED_ROOT : rootDir;
                    if (!seedBootSelection(root)) throw new Exception("记住的目录写不进去");
                    if (!writeBootScript(root)) throw new Exception("/data/adb/service.d 写不进去");
                    UiHelper.runOnUiSafe(this, () -> {
                        prefs().edit().putBoolean("autostart_cached", true).apply();
                        suppressAutostartSwitch = true;
                        swAutostart.setChecked(true);
                        swAutostart.jumpDrawablesToCurrentState(); // 1.0.74：拇指定在最终位置，不和拨动动画叠出拖影
                        suppressAutostartSwitch = false;
                        autostartStatus.setText("开机约 10 秒后自动拉起守护进程，服务随之启动");
                        toast("开机自启已开启，重启手机就生效");
                    });
                } else {
                    DaemonManager.runSu("rm -f " + BOOT_SCRIPT, 5);
                    if (DaemonManager.runSu("test ! -e " + BOOT_SCRIPT + " && echo OK", 5) == null) {
                        throw new Exception("脚本删不掉");
                    }
                    UiHelper.runOnUiSafe(this, () -> {
                        prefs().edit().putBoolean("autostart_cached", false).apply();
                        suppressAutostartSwitch = true;
                        swAutostart.setChecked(false);
                        swAutostart.jumpDrawablesToCurrentState(); // 1.0.74：拇指定在最终位置，不和拨动动画叠出拖影
                        suppressAutostartSwitch = false;
                        autostartStatus.setText("未开启：重启手机后要手动打开 App，守护进程才会起来。");
                        toast("开机自启已关闭");
                    });
                }
            } catch (Exception e) {
                UiHelper.runOnUiSafe(this, () -> {
                    suppressAutostartSwitch = true;
                    swAutostart.setChecked(!enable);
                    swAutostart.jumpDrawablesToCurrentState(); // 1.0.74：拇指定在最终位置，不和拨动动画叠出拖影
                    suppressAutostartSwitch = false;
                    autostartStatus.setText("操作失败：" + e.getMessage());
                    toast("开机自启设置失败：" + e.getMessage());
                });
            } finally {
                UiHelper.runOnUiSafe(this, () -> {
                    autostartBusy = false;
                    swAutostart.setEnabled(true);
                });
            }
        }).start();
    }

    /** 首页守护进程开关关掉时：退出守护进程（服务继续跑，只是 App 不管了）。
     * 再打开开关就重新拉起。不弹确认框，开关随时能再打开。 */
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

    private void saveInterval() {
        String v = etInterval.getText().toString().trim();
        int n;
        try { n = Integer.parseInt(v); } catch (Exception e) { toast("请输入数字"); return; }
        if (n < 10 || n > 3600) { toast("间隔只能是 10-3600 秒"); return; }
        runCmd("sched.check", String.valueOf(n));
    }



    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
