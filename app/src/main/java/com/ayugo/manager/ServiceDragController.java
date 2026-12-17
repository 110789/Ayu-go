package com.ayugo.manager;

import android.view.MotionEvent;
import android.widget.LinearLayout;

/** 服务卡片长按拖拽排序：拖拽状态、落点计算与排序持久化（svc.reorder）。
 *  只经 Host 接口取数据/回调宿主，不持有 MainActivity。 */
final class ServiceDragController {
    interface Host {
        android.app.Activity context();
        Models.Report report();
        LinearLayout servicesContainer();
        android.widget.ScrollView mainScroll();
        DaemonClient client();
        android.os.Handler uiHandler();
        int touchSlop();
        int dp(float v);
        void toast(String s);
        void renderServices();
        void refreshReport(boolean silent);
    }

    private final Host host;
    boolean svcDragging = false;
    int dragPointerId = -1;
    long suppressSvcClickUntilMs = 0;
    boolean dragPending = false;
    LinearLayout dragCard = null;
    LinearLayout dragSec = null;
    java.util.ArrayList<android.view.View> dragCards = null;
    java.util.ArrayList<String> dragVisibleIds = null;
    int dragFromIndex = -1;
    int dragTargetIndex = -1;
    float dragDownRawX = 0f;
    float dragDownRawY = 0f;
    float dragLastRawY = 0f;
    float dragStartTransY = 0f;
    LinearLayout dragPendingCard = null;
    LinearLayout dragPendingSec = null;
    String dragPendingId = null;
    private final int[] locTmp = new int[2];
    private final int[] scrollLocTmp = new int[2];
    final Runnable dragLongPressRunnable = () -> {
        if (!dragPending || dragPendingCard == null) return;
        startSvcDrag();
    };

    ServiceDragController(Host host) { this.host = host; }

    boolean isActive() { return svcDragging || dragPending; }
    boolean isClickSuppressed() {
        return android.os.SystemClock.uptimeMillis() < suppressSvcClickUntilMs;
    }

    void destroy() {
        cancelSvcDragPending();
        cancelSvcDragState();
    }

    // ---------- 服务卡片长按拖拽排序（1.0.131） ----------

    /** 只取消“等长按”状态（长按还没到、或手指已挪开）：拖拽还没开始，不用复位任何位移。 */
    void cancelSvcDragPending() {
        host.uiHandler().removeCallbacks(dragLongPressRunnable);
        dragPending = false;
        dragPendingCard = null;
        dragPendingSec = null;
        dragPendingId = null;
        dragPointerId = -1;
    }

    /** 拖拽/待长按状态全清零（renderServices 重建视图时调：旧卡片视图马上被销毁，
     *  不用复位位移；也不发命令——顺序没提交，界面按原顺序重建）。 */
    void cancelSvcDragState() {
        cancelSvcDragPending();
        svcDragging = false;
        dragCard = null;
        dragSec = null;
        dragCards = null;
        dragVisibleIds = null;
        dragFromIndex = -1;
        dragTargetIndex = -1;
        if (host.mainScroll() != null) host.mainScroll().requestDisallowInterceptTouchEvent(false);
    }

    /** 某个指针的 raw 坐标：getRawX(int) 要 API 29，minSdk 26 不能直接用，
     *  按指针 0 的 raw 与 local 差值换算（同一事件里差值对所有指针相同）。 */
    static float rawXOf(MotionEvent ev, int idx) {
        return ev.getX(idx) + (ev.getRawX() - ev.getX(0));
    }

    static float rawYOf(MotionEvent ev, int idx) {
        return ev.getY(idx) + (ev.getRawY() - ev.getY(0));
    }

    /** 服务卡片的触摸入口（挂在整张卡片 dragSec 与图标上）。
     *  只有“按下时手指落在图标的 48dp 点击区上”才可能进入拖拽；落在框外
     *  一律返回 false，点按展开、点图标启停、ScrollView 滚动都不受影响。
     *  多指时只认主指针（按下图标的那根，dragPointerId）：其它手指的
     *  MOVE/UP 一律忽略，不挪卡、不结束拖拽、也不抢待长按；主指针抬起
     *  才取消待长按或结束拖拽。长按超时前主指针挪出 touch slop、或抬起、
     *  或被 ScrollView 抢走（ACTION_CANCEL），都取消待长按，当成普通点按；
     *  长按一到就进拖拽，此后主指针的 MOVE/UP 全吃掉（返回 true），
     *  dragSec 的 onClick 收不到 UP，松手不会误触发展开。 */
    boolean onSvcCardTouch(LinearLayout dragSec, android.view.View iconView, String svcId,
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
                dragPendingCard = (LinearLayout) dragSec.getParent();
                dragPendingSec = dragSec;
                dragPendingId = svcId;
                dragDownRawX = ev.getRawX();
                dragDownRawY = ev.getRawY();
                dragLastRawY = ev.getRawY();
                host.uiHandler().postDelayed(dragLongPressRunnable,
                        android.view.ViewConfiguration.getLongPressTimeout());
                return false;
            }
            case MotionEvent.ACTION_MOVE: {
                if (!dragPending) return false;
                int idx = ev.findPointerIndex(dragPointerId);
                if (idx < 0) return false; // 主指针不在这批事件里，不动
                float rawX = rawXOf(ev, idx), rawY = rawYOf(ev, idx);
                dragLastRawY = rawY;
                int slop = host.touchSlop();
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
    void startSvcDrag() {
        if (!dragPending || dragPendingCard == null || dragPendingId == null) return;
        // 收集当前可见卡片：servicesContainer 的孩子里带 String tag 的就是服务卡，
        // “没有正在运行的服务”那行占位文字没 tag，自然跳过。
        java.util.ArrayList<android.view.View> dragCards = new java.util.ArrayList<>();
        java.util.ArrayList<String> ids = new java.util.ArrayList<>();
        for (int i = 0; i < host.servicesContainer().getChildCount(); i++) {
            android.view.View child = host.servicesContainer().getChildAt(i);
            Object tag = child.getTag();
            if (tag instanceof String) {
                dragCards.add(child);
                ids.add((String) tag);
            }
        }
        int from = ids.indexOf(dragPendingId);
        if (from < 0 || dragCards.size() < 2 || !dragCards.contains(dragPendingCard)) {
            // 只有一张卡、或列表中途被重建：这次长按就当没发生，清掉 dragPending，
            // 后面的 UP 正常走点按展开。
            cancelSvcDragPending();
            return;
        }
        this.dragCards = dragCards;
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
        dragCard.setTranslationZ(host.dp(8));
        dragCard.setScaleX(1.03f);
        dragCard.setScaleY(1.03f);
        dragCard.requestDisallowInterceptTouchEvent(true);
        if (host.mainScroll() != null) host.mainScroll().requestDisallowInterceptTouchEvent(true);
    }

    /** 拖拽中手指移动：被拖卡片跟手指走（夹在容器上下沿内），算出落点，
     *  落点变了就让别的卡片平移让出位置；拖到边沿时 ScrollView 跟着滚一段。 */
    void onSvcDragMove(float rawY) {
        if (!svcDragging || dragCard == null || dragCards == null || dragVisibleIds == null) return;
        if (host.mainScroll() != null) host.mainScroll().requestDisallowInterceptTouchEvent(true);
        float minT = -dragCard.getTop();
        float maxT = host.servicesContainer().getHeight() - dragCard.getTop() - dragCard.getHeight();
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
    void applySvcDragShifts() {
        if (dragCards == null || dragCard == null) return;
        float step = dragCard.getHeight() + host.dp(12);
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
    void autoScrollForSvcDrag() {
        if (host.mainScroll() == null || dragCard == null) return;
        int[] cardLoc = locTmp;
        dragCard.getLocationOnScreen(cardLoc);
        int[] scrollLoc = scrollLocTmp;
        host.mainScroll().getLocationOnScreen(scrollLoc);
        int edge = host.dp(72);
        int topEdge = scrollLoc[1] + edge;
        int bottomEdge = scrollLoc[1] + host.mainScroll().getHeight() - edge;
        if (cardLoc[1] < topEdge) {
            host.mainScroll().scrollBy(0, -host.dp(16));
        } else if (cardLoc[1] + dragCard.getHeight() > bottomEdge) {
            host.mainScroll().scrollBy(0, host.dp(16));
        }
    }

    /** 松手：没换位就把所有卡片弹回原位、不发命令；换位了就提交新顺序。
     *  UP 已被触摸监听吃掉，dragSec 的 onClick 不会触发，不用另设标志位防误触。 */
    void endSvcDrag() {
        if (!svcDragging) return;
        svcDragging = false;
        if (host.mainScroll() != null) host.mainScroll().requestDisallowInterceptTouchEvent(false);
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
    boolean commitSvcReorder(java.util.ArrayList<String> newVisible) {
        if (host.report() == null) return false;
        // 全量 id：优先用 report.allServiceIds（守护进程配置里的完整顺序，
        // 含 svc.hide 藏起来的服务——svc.reorder 要求精确全排列，少一个都会被拒；
        // 它为空时才退回显示用的 report.services）。
        java.util.ArrayList<String> fullIds = new java.util.ArrayList<>();
        if (host.report().allServiceIds != null && !host.report().allServiceIds.isEmpty()) {
            fullIds.addAll(host.report().allServiceIds);
        } else {
            for (Models.Svc s : host.report().services) fullIds.add(s.id);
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
        java.util.ArrayList<Models.Svc> prevOrder = new java.util.ArrayList<>(host.report().services);
        java.util.HashMap<String, Models.Svc> byId = new java.util.HashMap<>();
        for (Models.Svc s : host.report().services) byId.put(s.id, s);
        java.util.ArrayList<Models.Svc> reordered = new java.util.ArrayList<>();
        for (String id : newFull) {
            Models.Svc s = byId.get(id);
            if (s != null) reordered.add(s);
        }
        if (reordered.size() != prevOrder.size()) return false; // id 对不上，不动
        host.report().services.clear();
        host.report().services.addAll(reordered);
        // 全量顺序也同步乐观更新：刷新回来前再拖一次时，
        // 映射用的还是旧全量顺序会把第一次拖拽撤销掉。
        java.util.ArrayList<String> prevFullIds = new java.util.ArrayList<>(host.report().allServiceIds);
        host.report().allServiceIds.clear();
        host.report().allServiceIds.addAll(newFull);
        host.renderServices();
        // 发给守护进程：svc.reorder，data 直接是全量 id 的 JSON 字符串数组
        //（不是 {"ids": [...]} 对象：Go 侧 cmdReorderServices 按 []string 解析 data，
        // 对象会报“参数格式错误”；Data 为空时 Go 才改走 Args，App 走 Data 这条路）。
        // 注意：老守护进程没有这条命令，会回“未知命令: svc.reorder”，同样走拒绝分支恢复。
        DaemonClient c = host.client();
        if (c == null) {
            host.report().services.clear();
            host.report().services.addAll(prevOrder);
            host.report().allServiceIds.clear();
            host.report().allServiceIds.addAll(prevFullIds);
            host.renderServices();
            host.toast("守护进程还没连上，顺序没存上");
            return true;
        }
        final java.util.ArrayList<String> sendIds = newFull;
        final java.util.ArrayList<Models.Svc> prev = prevOrder;
        final Models.Report sentReport = host.report();
        new Thread(() -> {
            try {
                org.json.JSONArray ids = new org.json.JSONArray();
                for (String id : sendIds) ids.put(id);
                c.cmdDataArray("svc.reorder", ids);
                UiHelper.runOnUiSafe(host.context(), () -> host.refreshReport(false));
            } catch (Exception e) {
                UiHelper.runOnUiSafe(host.context(), () -> {
                    // 期间已刷到新报告时别拿旧顺序盖掉新数据，只提示。
                    if (host.report() == sentReport) {
                        host.report().services.clear();
                        host.report().services.addAll(prev);
                        host.report().allServiceIds.clear();
                        host.report().allServiceIds.addAll(prevFullIds);
                        host.renderServices();
                    }
                    host.toast("排序没存上，已恢复原顺序：" + e.getMessage());
                });
            }
        }).start();
        return true;
    }

}
