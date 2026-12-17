package com.ayugo.manager;

import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;


/** 服务/任务列表展示：筛选、卡片构建、展开态与长按拖拽排序。操作动作经 host 转交 ServiceActionController。 */
final class ServiceListController {
    private final MainActivity host;
    final ServiceDragController drag;
    int svcFilter = 1;
    String expandedSvcId = null;
    String expandedTaskId = null;
    boolean servicesDirty = true;
    boolean tasksDirty = true;

    ServiceListController(MainActivity host, ServiceDragController drag) {
        this.host = host;
        this.drag = drag;
    }

    /** Activity 销毁：取消拖拽待长按状态。 */
    void destroy() {
        drag.destroy();
    }

    /** 服务页筛选小 pill 的选中态（1.0.138）：选中是蓝底白字，未选中是灰底灰字。 */
    void setSvcFilterPills() {
        if (host.filterRunning == null || host.filterStopped == null) return;
        boolean running = svcFilter == 1;
        host.filterRunning.setBackgroundResource(running
                ? R.drawable.bg_filter_selected : R.drawable.bg_pill);
        host.filterRunning.setTextColor(host.getColor(running
                ? R.color.tab_selected_text : R.color.text_secondary));
        host.filterRunning.setTypeface(null, running ? android.graphics.Typeface.BOLD
                : android.graphics.Typeface.NORMAL);
        host.filterStopped.setBackgroundResource(!running
                ? R.drawable.bg_filter_selected : R.drawable.bg_pill);
        host.filterStopped.setTextColor(host.getColor(!running
                ? R.color.tab_selected_text : R.color.text_secondary));
        host.filterStopped.setTypeface(null, !running ? android.graphics.Typeface.BOLD
                : android.graphics.Typeface.NORMAL);
    }

    /** 任务分类小标题：灰色小字。 */
    TextView sectionLabel(String text) {
        TextView tv = new TextView(host);
        tv.setText(text);
        tv.setTextSize(14);
        tv.setTextColor(host.getColor(R.color.text_secondary));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.setMargins(host.dp(8), host.dp(4), 0, host.dp(8));
        tv.setLayoutParams(lp);
        return tv;
    }

    void renderServices() {
        renderServices(false);
    }

    void renderServices(boolean isHeal) {
        servicesDirty = false;
        // 1.0.131：重建会销毁正在拖的卡片视图，先把拖拽/待长按状态清掉
        //（不发命令、不改顺序；界面按原顺序重建，这次拖拽就当没发生）。
        if (drag.isActive()) drag.cancelSvcDragState();
        host.servicesContainer.removeAllViews();
        if (host.report == null || host.report.services.isEmpty()) {
            host.servicesContainer.addView(host.serviceAction.simpleText("暂无服务"));
            return;
        }
        // 先筛出要显示的服务（1.0.68：改回“一服务一张卡”，用户说之前那个点一下会全部显示）。
        java.util.ArrayList<Models.Svc> list = new java.util.ArrayList<>();
        for (Models.Svc s : host.report.services) {
            if (svcFilter == 1 && !s.running) continue;
            if (svcFilter == 2 && s.running) continue;
            list.add(s);
        }
        int shown = list.size();
        for (Models.Svc s : list) {
            LinearLayout card = new LinearLayout(host);
            card.setOrientation(LinearLayout.VERTICAL);
            card.setBackgroundResource(R.drawable.bg_glass_card);
            card.setElevation(0f);
            // 1.0.160：卡片按压晕开（20dp 圆角版，与卡片同弧度）。
            card.setForeground(host.getDrawable(R.drawable.fg_press_tint_card));
            // 1.0.223：服务卡与定时任务卡同规格（内边距/卡间距/图标/标题/信息行全一致）。
            card.setPadding(host.dp(14), host.dp(4), host.dp(14), host.dp(4));
            card.setTag(s.id); // 1.0.131：拖拽时按 tag 认出可见卡片的服务 id
            card.addView(serviceSection(s));
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            lp.setMargins(0, 0, 0, host.dp(10));
            card.setLayoutParams(lp);
            host.servicesContainer.addView(card);
        }
        if (shown == 0) {
            // 1.0.114：没有取消筛选的路了，按当前格子说清楚。
            host.servicesContainer.addView(host.serviceAction.simpleText(svcFilter == 1 ? "没有正在运行的服务"
                    : (svcFilter == 2 ? "没有未运行的服务" : "暂无服务")));
            return;
        }
        // 1.0.70：每次渲染后下一帧就自动再画一次（post()，不是 300ms 定时）。
        // 审查结论：第一遍布局量出来的尺寸是错的，第二遍才对；300ms 定时让坏的第一帧
        // 在屏幕上停了 300ms，用户看得到、截图也抓得到；改成下一帧，坏帧只存活一帧。
        // 重画里不再套重画（isHeal=true），不会循环。
        if (!isHeal) {
            host.servicesContainer.post(() -> {
                if (host.report == null) return;
                // 已切走就不在后台重建，记脏等切回来再建。
                if (host.currentTab == 1) renderServices(true);
                else servicesDirty = true;
            });
        }
    }

    /** 服务条目（1.0.67 起按用户发的 v2 图）：
     *  每服务一张卡，行与行之间只靠留白分开、无分隔线；每行第一行是图标 + 名字 +
     *  守护/自启蓝标签（无展开箭头，点图标启停、点卡片展开），第二行是 PID · 内存 · 运行；
     *  已放弃重启红字常显；展开后才显示五个操作按钮。 */
    /** 服务卡名字后面的蓝标签（1.0.66，按用户发的图）：浅蓝底 + 蓝字，只在开启时显示。 */
    TextView svcTag(String text) {
        TextView c = new TextView(host);
        c.setText(text);
        c.setTextSize(13);
        c.setTypeface(null, android.graphics.Typeface.BOLD);
        c.setTextColor(host.getColor(R.color.chip_on_text));
        c.setBackgroundResource(R.drawable.bg_svc_chip_blue);
        c.setPadding(host.dp(8), host.dp(3), host.dp(8), host.dp(3));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.setMargins(host.dp(8), 0, 0, 0);
        c.setLayoutParams(lp);
        return c;
    }

    /** 服务行最前面的图标（方向 A）：48dp 点击区里居中放 40dp 圆角图标（1.0.223 与任务卡统一） +
     *  右下角 13dp 状态小点（小点带一圈卡片底色的描边，和图标底分开）；
     *  停了的服务整块变灰 + 灰点。实色主色底 + 白字形（SvcIcon.tileView）；
     *  官方 logo 是淡底、不染色；图标是 "none" 时 48dp 占位里居中一个
     *  12dp 圆点，占位与有图标时同尺寸、行高不跳；"letter" 时圆角底里
     *  放服务名首字母。外层 48dp 点击区，右侧文字列左边距 8dp，与任务卡一致。 */
    View svcIconView(Models.Svc s) {
        String icon = SvcIcon.resolve(s);
        // A6-P2-7：存量未知图标（手改配置、跨版本删图标后读到的旧值）
        // drawable() 返回 0，setImageResource(0) 会把图清掉、只剩一块
        // 空色块——回退到首字母分支，至少有个图案。
        if (!"none".equals(icon) && !"letter".equals(icon) && SvcIcon.drawable(icon) == 0) {
            icon = "letter";
        }
        android.widget.FrameLayout wrap = new android.widget.FrameLayout(host);
        LinearLayout.LayoutParams wp = new LinearLayout.LayoutParams(host.dp(48), host.dp(48));
        wrap.setLayoutParams(wp);
        if ("none".equals(icon)) {
            View dot = new View(host);
            dot.setBackgroundResource(s.running ? R.drawable.bg_dot_green : R.drawable.bg_dot_gray);
            android.widget.FrameLayout.LayoutParams dotp =
                    new android.widget.FrameLayout.LayoutParams(host.dp(12), host.dp(12));
            dotp.gravity = Gravity.CENTER;
            dot.setLayoutParams(dotp);
            wrap.addView(dot);
            return wrap;
        }
        // 方向 A 图标块（实色底 + 白字形 / 官方 logo 淡底不染色 / letter 实色底 + 白字），
        // 再在右下角叠一个状态小点。名字空时用标识当 letter 的字。
        String letterName = (s.name == null || s.name.trim().isEmpty()) ? s.id : s.name;
        android.widget.FrameLayout tile =
                (android.widget.FrameLayout) SvcIcon.tileView(host, icon, letterName, 40, s.running);
        android.widget.FrameLayout.LayoutParams tp =
                new android.widget.FrameLayout.LayoutParams(host.dp(40), host.dp(40));
        tp.gravity = Gravity.CENTER;
        tile.setLayoutParams(tp);
        View badge = new View(host);
        android.graphics.drawable.GradientDrawable badgeBg = new android.graphics.drawable.GradientDrawable();
        badgeBg.setShape(android.graphics.drawable.GradientDrawable.OVAL);
        badgeBg.setColor(host.getColor(s.running ? R.color.dot_running : R.color.dot_stopped));
        badgeBg.setStroke(host.dp(2), host.getColor(R.color.glass_card_fill));
        badge.setBackground(badgeBg);
        android.widget.FrameLayout.LayoutParams bp = new android.widget.FrameLayout.LayoutParams(host.dp(13), host.dp(13));
        bp.gravity = Gravity.BOTTOM | Gravity.END;
        bp.setMargins(0, 0, -host.dp(2), -host.dp(2));
        badge.setLayoutParams(bp);
        tile.addView(badge);
        wrap.addView(tile);
        return wrap;
    }

    /** 服务卡片（1.0.68 改回 1.0.66 的一服务一张卡，点本行展开后
     *  显示分隔线 + 五个操作按钮；同一时间只展开一行。 */
    LinearLayout serviceSection(Models.Svc s) {
        LinearLayout sec = new LinearLayout(host);
        sec.setOrientation(LinearLayout.VERTICAL);
        // 1.0.68：宽高显式写死（满宽 × 包内容），不靠默认参数，避免首次布局量错尺寸。
        sec.setLayoutParams(new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT));
        sec.setPadding(0, host.dp(8), 0, host.dp(8));
        // 点本行展开/收起操作按钮；图标和五个按钮自己会吃掉点击，不会误触展开。
        sec.setClickable(true);
        sec.setOnClickListener(v -> {
            if (drag.isClickSuppressed()) return;
            expandedSvcId = s.id.equals(expandedSvcId) ? null : s.id;
            renderServices();
        });
        // 1.0.131：长按图标拖拽排序（见 onSvcCardTouch）：触摸监听只在
        // “按下时落在图标上”才接管手势，其余一律放行，点按展开不受影响。

        // 第一行（1.0.74 起方案 A）：图标（圆角 + 右下角状态小点）+ 名字 + 守护/自启蓝标签。
        // 标签只在开启时显示（守护 = restart 崩溃守护，自启 = auto 开机自启）；不加展开箭头，点卡片本身展开。
        LinearLayout row = new LinearLayout(host);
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
        iconView.setOnTouchListener((v, ev) -> drag.onSvcCardTouch(sec, iconView, s.id, ev));
        iconView.setOnClickListener(v -> {
            if (drag.isClickSuppressed()) return;
            // 点左侧服务图标开启/关闭，延时 300ms 防误触，延时内再点一次
            // 就取消（postIconToggle）；点卡片其它区域展开操作，两者不重叠。
            boolean target = !s.running;
            host.serviceAction.postIconToggle("svc:" + s.id, () -> {
                if (host.serviceAction.isSvcStateNow(s.id, target)) return;
                iconView.setEnabled(false);
                host.serviceAction.runCmd(target ? "start" : "stop", () -> iconView.setEnabled(true), s.id);
            });
        });
        sec.setOnTouchListener((v, ev) -> drag.onSvcCardTouch(sec, iconView, s.id, ev));
        // 1.0.223：与任务卡一致——名字与信息行收进图标右侧竖列，信息行贴紧标题。
        LinearLayout texts = new LinearLayout(host);
        texts.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams tp2 = new LinearLayout.LayoutParams(0,
                LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
        tp2.setMargins(host.dp(8), 0, host.dp(4), 0);
        texts.setLayoutParams(tp2);
        LinearLayout nameRow = new LinearLayout(host);
        nameRow.setOrientation(LinearLayout.HORIZONTAL);
        nameRow.setGravity(Gravity.CENTER_VERTICAL);
        TextView name = new TextView(host);
        name.setText(s.name);
        name.setTextSize(18);
        name.setTypeface(null, android.graphics.Typeface.BOLD);
        name.setTextColor(host.getColor(R.color.text_primary));
        // 长名字省略号收尾，别把标签挤出卡片。
        name.setSingleLine(true);
        name.setEllipsize(android.text.TextUtils.TruncateAt.END);
        name.setLayoutParams(new LinearLayout.LayoutParams(0,
                LinearLayout.LayoutParams.WRAP_CONTENT, 1f));
        nameRow.addView(name);
        if (s.restart) nameRow.addView(svcTag("守护"));
        if (s.auto) nameRow.addView(svcTag("自启"));
        texts.addView(nameRow);
        row.addView(texts);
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
            TextView meta = new TextView(host);
            meta.setText(m.toString());
            meta.setTextSize(13.5f);
            meta.setTextColor(host.getColor(R.color.text_secondary));
            meta.setSingleLine(true);
            meta.setEllipsize(android.text.TextUtils.TruncateAt.END);
            LinearLayout.LayoutParams mp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            mp.setMargins(0, host.dp(2), 0, 0);
            meta.setLayoutParams(mp);
            texts.addView(meta);
        }

        // 守护进程放弃重启的提醒保留（红字），别因为换了卡片就丢了。
        if (s.gaveUp) {
            TextView giveUp = new TextView(host);
            giveUp.setText("已放弃重启");
            giveUp.setTextSize(13.5f);
            giveUp.setTextColor(host.getColor(R.color.danger));
            LinearLayout.LayoutParams gp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            gp.setMargins(0, host.dp(2), 0, 0);
            giveUp.setLayoutParams(gp);
            texts.addView(giveUp);
        }

        // 操作按钮（1.0.66）：默认收起，只有展开的卡片才显示，前面只留白、无分隔线（1.0.179）。
        // 点卡片切换展开；点图标启停不触发展开。收起时直接返回，已放弃重启红字仍在上面常显。
        if (expandedSvcId == null || !expandedSvcId.equals(s.id)) return sec;
        // 五个等分按钮：日志 / 调参 / 重启 / 编辑 / 删除。
        // 1.0.84 起：填了面板地址的服务多一个“UI”按钮（日志/调参/UI/
        // 重启/编辑/删除，共六个等分），点开全屏看这个二进制自带的网页面板；
        // 没填地址的还是原来五个。1.0.85 起：“UI”按钮和其他按钮同样式，不突出。
        LinearLayout btns = new LinearLayout(host);
        btns.setOrientation(LinearLayout.HORIZONTAL);
        btns.setPadding(0, host.dp(10), 0, 0);
        btns.addView(host.serviceAction.smallButton("日志", v -> host.serviceAction.openLog(s.name, s.logPath)));
        btns.addView(host.serviceAction.smallButton("调参", v -> host.serviceAction.openTune(s)));
        if (!PanelActivity.resolvePanelUrl(s.url, s.port).isEmpty()) {
            btns.addView(host.serviceAction.smallButton("UI", v -> host.serviceAction.openPanel(s)));
        }
        btns.addView(host.serviceAction.smallButton("重启", v -> host.serviceAction.runCmd("restart", s.id)));
        btns.addView(host.serviceAction.smallButton("编辑", v -> host.serviceAction.openEditService(s)));
        Button del = host.serviceAction.smallButton("删除", v -> host.serviceAction.confirmDeleteService(s));
        del.setTypeface(null, android.graphics.Typeface.BOLD); // 只去红字，加粗保留（和以前一样）
        btns.addView(del);
        host.serviceAction.noTrailingMargin(btns);
        sec.addView(btns);
        return sec;
    }

    // ---------- 任务卡片 ----------

    void renderTasks() {
        tasksDirty = false;
        host.tasksContainer.removeAllViews();
        if (host.report == null || host.report.tasks.isEmpty()) {
            host.tasksContainer.addView(host.serviceAction.simpleText("暂无定时任务"));
            return;
        }
        // 1.0.205：按触发类型分组（定时/开机后/事件/已停用），组内保持配置顺序。
        java.util.LinkedHashMap<String, java.util.ArrayList<Models.Task>> tgroups =
                new java.util.LinkedHashMap<>();
        for (String g : new String[]{"定时", "开机后", "事件", "已停用"}) {
            tgroups.put(g, new java.util.ArrayList<>());
        }
        for (Models.Task task : host.report.tasks) {
            tgroups.get(taskGroupOf(task)).add(task);
        }
        boolean first = true;
        for (java.util.Map.Entry<String, java.util.ArrayList<Models.Task>> e : tgroups.entrySet()) {
            if (e.getValue().isEmpty()) continue;
            host.tasksContainer.addView(sectionLabel(e.getKey()));
            first = true;
            for (Models.Task t : e.getValue()) {
            LinearLayout card = new LinearLayout(host);
            card.setOrientation(LinearLayout.VERTICAL);
            card.setBackgroundResource(R.drawable.bg_glass_card);
            card.setElevation(0f);
            // 1.0.160：卡片按压晕开（20dp 圆角版，与卡片同弧度）。
            card.setForeground(host.getDrawable(R.drawable.fg_press_tint_card));
            card.setPadding(host.dp(14), host.dp(4), host.dp(14), host.dp(4));
            card.addView(taskSection(t));
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            if (!first) lp.topMargin = host.dp(10);
            card.setLayoutParams(lp);
            host.tasksContainer.addView(card);
            first = false;
            }
        }
    }

    /** 任务分组：禁用归已停用；boot@ 归开机后；
     *  daily@/week@/month@/every@ 归定时（与守护进程触发写法一致）；
     *  其余事件触发归事件。 */
    String taskGroupOf(Models.Task t) {
        if (!t.enabled) return "已停用";
        String trig = t.trigger == null ? "" : t.trigger.trim();
        if (trig.startsWith("boot@")) return "开机后";
        if (trig.startsWith("daily@") || trig.startsWith("week@")
                || trig.startsWith("month@") || trig.startsWith("every@")) return "定时";
        return "事件";
    }

    /** 任务条目（Miuix：大卡里的一行）：图标 + 名字（无开关，点左侧图标启用/禁用，
     * 启用时图标彩色+名字主色、禁用时图标变灰+名字次色）；触发信息在标题正下方一行；
     * 按钮一行四个等分（1.0.54 起，紧凑版）：运行叫“运行”不叫“立即运行”，四个两字钮一样宽。
     * 1.0.137：默认收起，点卡片展开后显示四个操作按钮（无分隔线）（和服务卡一样，同一时间只展开一张卡）。 */
    LinearLayout taskSection(Models.Task t) {
        LinearLayout sec = new LinearLayout(host);
        sec.setOrientation(LinearLayout.VERTICAL);
        // 1.0.137：宽高显式写死（满宽 × 包内容），和服务卡一样，点按区域盖满整张卡。
        sec.setLayoutParams(new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT));
        sec.setPadding(0, host.dp(8), 0, host.dp(8));
        // 点卡片展开/收起操作按钮；左侧图标和四个按钮自己会吃掉点击，不会误触展开。
        sec.setClickable(true);
        sec.setOnClickListener(v -> {
            // 1.0.165：回到 1.0.159 的无动画即时展开——只切换展开态、重建，按钮行立即出现/消失。
            expandedTaskId = t.id.equals(expandedTaskId) ? null : t.id;
            renderTasks();
        });

        LinearLayout row = new LinearLayout(host);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(Gravity.CENTER_VERTICAL);
        // 1.0.130：任务图标（方向 A，40dp 实色底（1.0.222 缩小） + 白字形 / 官方 logo 淡底不染色 /
        // letter 实色底 + 白首字母；""=自动按名字推断首字母；禁用的任务整块变灰）。
        // 没图标（"none"）时 tileView 返回空块，48dp 点击区里只占位，
        // 与有图标时同尺寸。点击区 48dp、图标块 40dp 居中。
        String taskIcon = SvcIcon.resolveTask(t);
        if (!"none".equals(taskIcon) && !"letter".equals(taskIcon)
                && SvcIcon.drawable(taskIcon) == 0) {
            taskIcon = "letter";
        }
        android.widget.FrameLayout icon = new android.widget.FrameLayout(host);
        icon.setLayoutParams(new LinearLayout.LayoutParams(host.dp(48), host.dp(48)));
        android.view.View tile = SvcIcon.tileView(host, taskIcon, t.name, 40, t.enabled);
        android.widget.FrameLayout.LayoutParams tp =
                new android.widget.FrameLayout.LayoutParams(host.dp(40), host.dp(40));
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
            host.serviceAction.postIconToggle("task:" + t.id, () -> {
                if (host.serviceAction.isTaskEnabledNow(t.id, target)) return;
                icon.setEnabled(false);
                host.serviceAction.runCmd(target ? "task.on" : "task.off", () -> icon.setEnabled(true), t.id);
            });
        });
        // 1.0.222：名字与触发信息收进图标右侧竖列，触发行上移贴紧标题，
        // 卡片整体变矮；触发信息一行显示、超长省略号收尾。
        LinearLayout texts = new LinearLayout(host);
        texts.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams tp2 = new LinearLayout.LayoutParams(0,
                LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
        tp2.setMargins(host.dp(8), 0, host.dp(4), 0);
        texts.setLayoutParams(tp2);
        TextView name = new TextView(host);
        name.setText(t.name);
        name.setTextSize(18);
        name.setTypeface(null, android.graphics.Typeface.BOLD);
        // 禁用时名字也跟着变次色，和图标变灰一起区分启用态（无开关后靠颜色看状态）。
        name.setTextColor(host.getColor(t.enabled ? R.color.text_primary : R.color.text_secondary));
        name.setSingleLine(true);
        name.setEllipsize(android.text.TextUtils.TruncateAt.END);
        texts.addView(name);
        row.addView(texts);
        sec.addView(row);

        TextView meta = new TextView(host);
        // 1.0.222：结果直接写人话——成功显示“成功”，失败才显示代码
        // “失败 rc=X”并上色（rc=2 琥珀色、其他非零红色），未跑过显示“未运行”。
        String resultText = t.lastUnix <= 0 ? "未运行"
                : t.lastRc == 0 ? "成功" : "失败 rc=" + t.lastRc;
        // 1.0.222：一行显示，上次时间省掉年份（MM-dd HH:mm）腾宽度。
        String lastText = Models.fmtTime(t.lastUnix);
        if (lastText.length() == 16) lastText = lastText.substring(5);
        String metaPrefix = "触发：" + (t.text == null || t.text.isEmpty() ? t.trigger : t.text)
                + " · 上次：" + lastText + " · ";
        String metaText = metaPrefix + resultText
                + (t.running ? " · 正在运行" : "");
        android.text.SpannableStringBuilder metaSb =
                new android.text.SpannableStringBuilder(metaText);
        if (t.lastUnix > 0 && t.lastRc != 0) {
            // 按前缀长度定位，不用 indexOf——触发文案里含同名文字时会错位。
            int rcStart = metaPrefix.length();
            int rcEnd = rcStart + resultText.length();
            metaSb.setSpan(new android.text.style.ForegroundColorSpan(host.getColor(
                    t.lastRc == 2 ? R.color.pill_warn_text : R.color.danger)),
                    rcStart, rcEnd, android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
        }
        meta.setText(metaSb);
        meta.setTextSize(13.5f);
        meta.setTextColor(host.getColor(R.color.text_secondary));
        meta.setSingleLine(true);
        meta.setEllipsize(android.text.TextUtils.TruncateAt.END);
        LinearLayout.LayoutParams mp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        mp.setMargins(0, host.dp(2), 0, 0);
        meta.setLayoutParams(mp);
        texts.addView(meta);

        // 操作按钮（1.0.137）：默认收起，只有展开的卡片才显示，前面只留白、无分隔线（1.0.179）。
        // 点卡片切换展开；点图标启停不触发展开。收起时直接返回。
        if (expandedTaskId == null || !expandedTaskId.equals(t.id)) return sec;
        // 按钮一行四个等分（1.0.54 起，紧凑版）：运行/日志/编辑/删除。
        LinearLayout btns = new LinearLayout(host);
        btns.setOrientation(LinearLayout.HORIZONTAL);
        btns.setPadding(0, host.dp(10), 0, 0);
        btns.addView(host.serviceAction.smallButtonPrimary("运行", v -> host.serviceAction.runCmd("task.run", t.id)));
        btns.addView(host.serviceAction.smallButton("日志", v -> host.serviceAction.openLog(t.name, t.logPath)));
        btns.addView(host.serviceAction.smallButton("编辑", v -> host.serviceAction.openEditTask(t)));
        Button del = host.serviceAction.smallButton("删除", v -> host.serviceAction.confirmDeleteTask(t));
        del.setTypeface(null, android.graphics.Typeface.BOLD); // 只去红字，加粗保留（和以前一样）
        btns.addView(del);
        host.serviceAction.noTrailingMargin(btns);
        sec.addView(btns);
        return sec;
    }
}
