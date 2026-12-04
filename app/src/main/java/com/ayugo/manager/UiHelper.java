package com.ayugo.manager;

import android.app.Activity;
import android.content.Context;
import android.content.SharedPreferences;
import android.content.res.Configuration;
import android.graphics.Color;
import android.view.View;
import android.view.Window;

import org.json.JSONArray;

/** 表单页共用的小工具：从保存的配置目录重建 IPC 客户端、生成标识、切分启动参数、全面屏。 */
public class UiHelper {

    /** 后台线程的 UI 回调守卫：页面已销毁时不跑，避免 setText 到已销毁的页面，
     * 也不让后台线程多留 Activity 引用。 */
    public static void runOnUiSafe(Activity a, Runnable r) {
        a.runOnUiThread(() -> {
            if (a.isFinishing() || a.isDestroyed()) return;
            try {
                r.run();
            } catch (Exception e) {
                // 1.0.70：UI 回调一抛就整 App 闪退（B4）；守护进程 JSON 形态异常只应局部显示异常。
                android.util.Log.e("Ayu-go", "UI 回调异常", e);
                try {
                    android.widget.Toast.makeText(a, "显示异常：" + e.getMessage(),
                            android.widget.Toast.LENGTH_SHORT).show();
                } catch (Exception ignored) {
                }
            }
        });
    }

    /** 按 MainActivity 存下的 effective_root 重建客户端并 ping 通；不通抛异常。 */
    public static DaemonClient clientFromPrefs(Context ctx) throws Exception {
        SharedPreferences prefs = ctx.getSharedPreferences("ayu_native", Context.MODE_PRIVATE);
        String root = prefs.getString("effective_root", DaemonManager.FIXED_ROOT);
        if (root.isEmpty()) root = DaemonManager.FIXED_ROOT;
        String bin = DaemonManager.extractBinary(ctx);
        if (bin == null) throw new Exception("内嵌的 Ayu-go 取不出来，请重装 App");
        DaemonClient c = new DaemonClient(bin, root);
        try {
            c.ping();
        } catch (Exception e) {
            throw new Exception("守护进程连不上（" + e.getMessage() + "），请回主页点重试拉起守护进程");
        }
        return c;
    }

    /** 按名字生成标识：小写字母/数字/-/_，其余字符变 -（与面板的生成规则一致）。 */
    public static String slugify(String name) {
        String s = name.trim().toLowerCase(java.util.Locale.ROOT)
                .replaceAll("[^a-z0-9_-]+", "-")
                .replaceAll("^-+|-+$", "");
        return s.isEmpty() ? "" : s;
    }

    public static boolean validId(String id) {
        return id != null && id.matches("^[a-z0-9][a-z0-9_-]{0,31}$");
    }

    /** 启动参数按空白切分，同时理解引号（与 Go 的 strconv.Quote 对应）：
     * 双引号内可用反斜杠转义（引号、反斜杠、换行、制表、回车、十六进制与 Unicode 码点）；
     * 单引号内原样；引号外反斜杠转义下一字符。
     * 守护进程 report() 返回的 args 是 quote 后的字符串（如 --config "/data/my dir/x.json"），
     * 旧写法按空白切分会在编辑保存时把含空格的参数切碎。未闭合的引号按到行尾处理。 */
    public static JSONArray splitArgs(String args) {
        JSONArray a = new JSONArray();
        if (args == null) return a;
        StringBuilder cur = new StringBuilder();
        boolean hasToken = false;
        int i = 0, n = args.length();
        while (i < n) {
            char c = args.charAt(i);
            if (Character.isWhitespace(c)) {
                if (hasToken) { a.put(cur.toString()); cur.setLength(0); hasToken = false; }
                i++;
            } else if (c == '"') {
                hasToken = true;
                i++;
                while (i < n && args.charAt(i) != '"') {
                    char d = args.charAt(i);
                    if (d == '\\' && i + 1 < n) {
                        char e = args.charAt(i + 1);
                        switch (e) {
                            case 'a': cur.append('\u0007'); i += 2; break;
                            case 'b': cur.append('\b'); i += 2; break;
                            case 'f': cur.append('\f'); i += 2; break;
                            case 'v': cur.append('\u000B'); i += 2; break;
                            case 'n': cur.append('\n'); i += 2; break;
                            case 't': cur.append('\t'); i += 2; break;
                            case 'r': cur.append('\r'); i += 2; break;
                            case 'x':
                                if (i + 3 < n) {
                                    try { cur.append((char) Integer.parseInt(args.substring(i + 2, i + 4), 16)); i += 4; }
                                    catch (Exception ex) { cur.append(e); i += 2; }
                                } else { cur.append(e); i += 2; }
                                break;
                            case 'u':
                                if (i + 5 < n) {
                                    try { cur.append((char) Integer.parseInt(args.substring(i + 2, i + 6), 16)); i += 6; }
                                    catch (Exception ex) { cur.append(e); i += 2; }
                                } else { cur.append(e); i += 2; }
                                break;
                            default: cur.append(e); i += 2; break;
                        }
                    } else {
                        cur.append(d);
                        i++;
                    }
                }
                if (i < n) i++; // 跳过闭合引号
            } else if (c == '\'') {
                hasToken = true;
                i++;
                while (i < n && args.charAt(i) != '\'') {
                    cur.append(args.charAt(i));
                    i++;
                }
                if (i < n) i++; // 跳过闭合引号
            } else if (c == '\\' && i + 1 < n) {
                hasToken = true;
                cur.append(args.charAt(i + 1));
                i += 2;
            } else {
                hasToken = true;
                cur.append(c);
                i++;
            }
        }
        if (hasToken) a.put(cur.toString());
        return a;
    }

    /** 弹窗打开时把背后内容模糊一层（Android 12+ 的 RenderEffect 真模糊），关掉就还原。
     * 只在 dialog 已经 create 出来的对象上用，show 之前调。 */
    public static void blurBehind(android.app.Activity a, android.app.AlertDialog dialog) {
        blurBehind(a, dialog, null);
    }

    /** 带额外 dismiss 动作的 blurBehind：一个 Dialog 只能留一个 OnDismissListener，
     * 需要自己的 dismiss 动作时走这里，别在 blurBehind 之后再 setOnDismissListener——
     * 后调的会悄悄覆盖 blurBehind 的清模糊监听，关弹窗后整页一直糊着
     * （1.0.144 真机反馈，1.0.145 在导出导入弹窗里手动合并且修过；这个重载把
     * “清模糊 + 额外动作”收进同一个监听，以后不再靠人肉记得合并）。
     * SDK < 31 时不模糊，但 onDismiss 照样跑。 */
    public static void blurBehind(android.app.Activity a, android.app.AlertDialog dialog,
                                  Runnable onDismiss) {
        if (android.os.Build.VERSION.SDK_INT < 31) {
            if (onDismiss != null) dialog.setOnDismissListener(d -> onDismiss.run());
            return;
        }
        android.view.View decor = a.getWindow().getDecorView();
        dialog.setOnShowListener(d -> decor.setRenderEffect(
                android.graphics.RenderEffect.createBlurEffect(
                        24f, 24f, android.graphics.Shader.TileMode.CLAMP)));
        dialog.setOnDismissListener(d -> {
            decor.setRenderEffect(null);
            if (onDismiss != null) onDismiss.run();
        });
    }

    /** 当前是不是系统深色模式。 */
    public static boolean isNight(Context ctx) {
        int mode = ctx.getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK;
        return mode == Configuration.UI_MODE_NIGHT_YES;
    }

    /** KSU 原版风（1.0.32 起）：跟随系统深浅，浅色用 AppTheme.Light、深色用 AppTheme_Dark。
     * 必须在 setContentView 之前调（各 Activity onCreate 开头）。 */
    public static void applyTheme(Activity a) {
        a.setTheme(isNight(a) ? R.style.AppTheme_Dark : R.style.AppTheme_Light);
    }

    /** 全面屏：内容延伸到状态栏和导航栏后面，两栏透明；图标亮暗跟随当前主题
     *（浅色底用深色图标，深色底用浅色图标）。
     * API 30+ 用 WindowInsetsController（SYSTEM_UI_FLAG_* 已废弃）；30 以下保留旧写法。
     * 这里只换“怎么告诉系统画全面屏”，不碰 applyInsets 的键盘处理
     *（键盘高度进底部 padding + 焦点滚进可见区，那套逻辑原样保留）。
     * 1.0.36 教训：getInsetsController() 绝不能在 setContentView 之前调——这台机
     *（ColorOS / Android 17）上 PhoneWindow.getInsetsController() 内部直接取
     * DecorView，Decor 还没建出来就空指针，1.0.35 就是这么在 MainActivity.onCreate
     * 第 65 行闪退的；判空返回值拦不住，因为异常抛在取 controller 那一步。所以
     * 各 Activity 都把 setupEdgeToEdge 移到 setContentView 之后调，这里再包一层
     * try/catch，万一哪台机器取不到 controller 就退回旧写法，宁可图标亮暗不对
     * 也绝不能再闪退。 */
    public static void setupEdgeToEdge(Activity a) {
        Window w = a.getWindow();
        w.setStatusBarColor(Color.TRANSPARENT);
        w.setNavigationBarColor(Color.TRANSPARENT);
        if (android.os.Build.VERSION.SDK_INT >= 30) {
            w.setDecorFitsSystemWindows(false);
            try {
                android.view.WindowInsetsController c = w.getInsetsController();
                if (c != null) {
                    int mask = android.view.WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
                            | android.view.WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS;
                    c.setSystemBarsAppearance(isNight(a) ? 0 : mask, mask);
                    return;
                }
            } catch (Exception e) {
                // 取不到 controller：掉到底下的旧写法，绝不抛出去。
            }
        }
        int vis = View.SYSTEM_UI_FLAG_LAYOUT_STABLE
                | View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN
                | View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION;
        if (!isNight(a)) {
            vis |= View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR
                    | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR;
        }
        w.getDecorView().setSystemUiVisibility(vis);
    }

    /** 把系统栏的占位以 padding 补给根布局（只在原 padding 基础上加，不会重复叠加）。
     * 全面屏下 manifest 里的 adjustResize 不生效（内容画在系统栏后面时系统不帮着
     * 缩布局），键盘高度只能自己算进来：Android 11+ 底部取 systemBars 与键盘两者
     * 的最大值，键盘弹起就把内容顶到键盘上面，不然底部的输入框会被键盘盖住
     *（编辑任务改“超时秒数”时就是这么被挡住的，1.0.35 修）。
     * 1.0.15 曾把键盘排除在外治卡顿——那时每帧都 setPadding 且没有去重；现在
     * 去重还在（值没变就不碰 padding），键盘动画期间的逐帧变化本来就是正常
     * 的跟随效果。另：键盘弹起或焦点换到别的输入框时，把焦点框滚进可见区域。 */
    public static void applyInsets(View root) {
        if (root == null) return;
        // J-P2-7：lastImeHeight 是静态的，进页先清零，免得上个页面的键盘高度串到这页来算错滚动。
        lastImeHeight = 0;
        int[] orig = (int[]) root.getTag();
        if (orig == null) {
            orig = new int[]{root.getPaddingLeft(), root.getPaddingTop(),
                    root.getPaddingRight(), root.getPaddingBottom()};
            root.setTag(orig);
        }
        final int[] o = orig;
        final int[] last = new int[]{-1, -1};
        final int[] lastIme = new int[]{-1};
        root.setOnApplyWindowInsetsListener((v, insets) -> {
            int top, bottom;
            if (android.os.Build.VERSION.SDK_INT >= 30) {
                android.graphics.Insets sb = insets.getInsets(android.view.WindowInsets.Type.systemBars());
                int ime = insets.getInsets(android.view.WindowInsets.Type.ime()).bottom;
                boolean imeChanged = ime != lastIme[0];
                lastIme[0] = ime;
                lastImeHeight = ime;
                top = sb.top;
                bottom = Math.max(sb.bottom, ime);
                if (top != last[0] || bottom != last[1]) {
                    boolean bottomGrew = bottom > last[1];
                    last[0] = top;
                    last[1] = bottom;
                    v.setPadding(o[0], o[1] + top, o[2], o[3] + bottom);
                    // 底部占位变大（键盘弹起）时，把当前焦点输入框滚到可见区域；
                    // ime 高度本身变化也要复核一次：ColorOS 上 ime() 报 0 时 bottom
                    // 可能不变，光认 bottomGrew 就触发不到。
                    if (bottomGrew || imeChanged) scrollFocusIntoView(v);
                }
            } else {
                top = insets.getSystemWindowInsetTop();
                bottom = insets.getSystemWindowInsetBottom(); // 旧系统这值本身就含键盘高度
                if (top != last[0] || bottom != last[1]) {
                    boolean bottomGrew = bottom > last[1];
                    last[0] = top;
                    last[1] = bottom;
                    v.setPadding(o[0], o[1] + top, o[2], o[3] + bottom);
                    if (bottomGrew) scrollFocusIntoView(v);
                }
            }
            return insets;
        });
        // 键盘弹起时窗口本身变矮（adjustResize 路径）：ColorOS 上 ime() 可能报 0，
        // 光靠上面 insets 的 bottomGrew 触发不到，1.0.41 的编辑任务页就是这么被挡住的
        //（超时秒数那格）。布局变矮时也把焦点框滚进可见区，两条路互相兜底。
        root.addOnLayoutChangeListener((v, left, top, right, bottom, oldLeft, oldTop, oldRight, oldBottom) -> {
            if (bottom < oldBottom) scrollFocusIntoView(v);
        });
        // 键盘已经开着时点别的输入框：底部占位不变，靠焦点变化来滚
        root.getViewTreeObserver().addOnGlobalFocusChangeListener((oldF, newF) -> {
            if (newF != null && isDescendantOf(newF, root)) {
                scrollFocusIntoView(newF);
            }
        });
    }

    /** 最近一次收到的键盘高度（insets 的 ime().bottom），0 表示没收到/键盘没开。 */
    private static int lastImeHeight = 0;

    private static int dpPx(android.content.Context c, int dp) {
        return Math.round(dp * c.getResources().getDisplayMetrics().density);
    }

    /**
     * 把焦点输入框滚到键盘上面。
     * 前两次修法（1.0.35 / 1.0.42）都用的 requestRectangleOnScreen，1.0.42 实测还是挡住：
     * ScrollView 算“要不要滚”时只看自己的满高，根本不认 applyInsets 加的底部 padding——
     * 键盘把底下那块占了，它还以为输入框露着，就一动不动。这次不求系统滚，自己算：
     * 输入框底边 - 可见底边，差多少就滚多少。可见底边取窗口可见框与“屏幕高 - 键盘高”
     * 两者里小的，两条信号互相兜底；两条都没报键盘时按键盘占底下 45% 估，保证滚出键盘区。
     */
    /** 把焦点输入框滚到键盘上面，并约 350ms 后再复核一次（键盘动画
     * 200–300ms，焦点触发那次算的时候键盘还没弹出来，几何是错的；
     * 延迟复核等动画落定再算一次滚一次）。延迟复核只跑一次，不递归。 */
    private static void scrollFocusIntoView(View v) {
        scrollFocusIntoViewCore(v);
        v.postDelayed(() -> scrollFocusIntoViewCore(v), 350);
    }

    private static void scrollFocusIntoViewCore(View v) {
        View f = v.findFocus();
        if (f == null) f = v;
        android.widget.ScrollView sv = null;
        for (android.view.ViewParent p = f.getParent(); p != null; p = p.getParent()) {
            if (p instanceof android.widget.ScrollView) { sv = (android.widget.ScrollView) p; break; }
        }
        if (sv == null) {
            // 不在 ScrollView 里（主界面等）：老办法
            final View target = f;
            target.post(() -> target.post(() -> target.requestRectangleOnScreen(
                    new android.graphics.Rect(0, 0, target.getWidth(), target.getHeight()))));
            return;
        }
        final android.widget.ScrollView scroll = sv;
        final View target = f;
        // 连 post 两次：第一次跑的时候底部 padding 的布局可能还没落定，
        // 第二次再滚一次才算得准。
        target.post(() -> target.post(() -> {
            int[] loc = new int[2];
            target.getLocationOnScreen(loc);
            int fieldBottom = loc[1] + target.getHeight();
            android.graphics.Rect frame = new android.graphics.Rect();
            scroll.getWindowVisibleDisplayFrame(frame);
            int screenH = scroll.getResources().getDisplayMetrics().heightPixels;
            int visibleBottom = Math.min(frame.bottom, screenH - lastImeHeight);
            if (lastImeHeight <= 0 && frame.bottom >= screenH - dpPx(scroll.getContext(), 48)) {
                // 两条信号都没报键盘：按键盘占底下 45% 估，先把框滚到屏幕上半部。
                // 守卫用 48dp 容差：手势导航条、挖孔、圆角常扣掉十几 dp，2px 容差
                // 下这条兜底几乎永远触发不到。
                visibleBottom = screenH * 55 / 100;
            }
            int need = fieldBottom - visibleBottom + dpPx(scroll.getContext(), 8);
            if (need > 0) scroll.smoothScrollBy(0, need);
        }));
    }

    private static boolean isDescendantOf(View child, View ancestor) {
        // J-P1-3：父链顶端是 ViewRootImpl（不是 View），直接 (View) 强转会抛 ClassCastException
        // 闪退——监听器是整窗的，焦点落到 root_layout 外的视图（底部导航等）时就会走到这里。
        if (child == ancestor) return true;
        android.view.ViewParent p = child.getParent();
        while (p != null) {
            if (p == ancestor) return true;
            if (!(p instanceof View)) return false;
            p = ((View) p).getParent();
        }
        return false;
    }
}
