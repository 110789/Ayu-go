package com.ayugo.manager;

import android.app.Activity;
import android.content.Intent;
import android.content.res.Configuration;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.view.View;
import android.view.ViewGroup;
import android.view.WindowInsetsController;
import android.webkit.WebResourceError;
import android.webkit.WebResourceRequest;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Toast;

/** 服务面板（1.0.84 起）：打开某个服务自带的网页面板
 *  （比如 sing-box 的 http://127.0.0.1:9090）。面板地址存在服务
 *  配置的 url 字段里，编辑服务时填；卡片上的“UI”按钮只在
 *  地址非空时显示。
 *  1.0.96 起普通正常显示，不再强制全屏：1.0.85 的沉浸式全屏、
 *  1.0.87 的 SHORT_EDGES 挖孔模式、1.0.89 的 displayCutout 内边距
 *  全部拿掉，系统状态栏正常显示，WebView 按默认 fitsSystemWindows
 *  排在状态栏下面，内容不再贴着顶边、也不再伸进挖孔区，显示正好。
 *  返回键直接退出并杀掉 WebView，不在里面后退。
 *  1.0.88 加视频全屏：WebView 只设 WebViewClient 时，HTML5 视频的
 *  requestFullscreen 没人接，网页检测到全屏不可用就把全屏按钮置灰；
 *  补 WebChromeClient 的 onShowCustomView/onHideCustomView 承接全屏，
 *  返回键在全屏时先退全屏、再退面板。视频全屏是页面内的功能，
 *  1.0.98：状态栏跟随系统深浅。浅色模式下状态栏底色 #F5F5F7、图标深色
 *  （浅色状态栏外观），和面板顶部浅灰浑然一体、看得清；真机上系统
 *  画出的浅色图标是深灰不是纯黑，不刺眼。深色模式下不改，保持系统
 *  默认（深底+浅字）。无地址栏——面板是 WebView，本来就没有。 */
public class PanelActivity extends Activity {

    private WebView webView;
    private boolean loadFailed = false;
    // A7-P2-16：面板自身的 origin（intent 传进来的已归一化地址），
    // shouldOverrideUrlLoading 用它判同站：同站留 WebView 内，非面板
    // origin 的 http(s) 链接走外部浏览器。
    private String panelUrl = "";
    private Uri panelUri; // panelUrl 解析一次缓存，链接点击不再每次 Uri.parse
    // 1.0.88：当前视频全屏的自定义视图（非空 = 正在全屏）与它的回调。
    private android.view.View customView;
    private android.webkit.WebChromeClient.CustomViewCallback customViewCallback;
    // A6-P2-6：API 33+ 的系统返回回调（onCreate 里注册，onDestroy 反注册）。
    private android.window.OnBackInvokedCallback backCallback;

    /** 面板地址归一化（卡片、编辑页、面板页三处共用）：
     *  空 + port>0 → http://127.0.0.1:port；全是数字 → 当作端口；
     *  ":端口"（如 :9090）→ 当作端口；没写 http(s):// → loopback /
     *  私网地址补 http://，其余主机补 https://；否则原样；都空 → ""。
     *  A7-P2-15：无 scheme 时不再一律补 http://（明文），公网域名默认走 https。 */
    public static String resolvePanelUrl(String url, int port) {
        String u = url == null ? "" : url.trim();
        if (u.isEmpty()) {
            if (port > 0 && port <= 65535) return "http://127.0.0.1:" + port;
            return "";
        }
        if (isAllDigits(u)) return validPort(u) ? "http://127.0.0.1:" + u : "";
        // ":9090"（冒号+端口）→ http://127.0.0.1:9090（1.0.157：表单允许
        // 只填 :端口；不处理会落到下面拼成非法的 https://:9090）。
        if (u.startsWith(":") && isAllDigits(u.substring(1))) {
            return validPort(u.substring(1)) ? "http://127.0.0.1:" + u.substring(1) : "";
        }
        if (u.regionMatches(true, 0, "http://", 0, 7)
                || u.regionMatches(true, 0, "https://", 0, 8)) return u;
        return (isLocalOrPrivateHost(u) ? "http://" : "https://") + u;
    }

    private static boolean validPort(String s) {
        try {
            int n = Integer.parseInt(s);
            return n >= 1 && n <= 65535;
        } catch (Exception e) {
            return false;
        }
    }

    /** 全是数字（非空）时返回 true。 */
    private static boolean isAllDigits(String s) {
        if (s == null || s.isEmpty()) return false;
        for (int i = 0; i < s.length(); i++) {
            if (!Character.isDigit(s.charAt(i))) return false;
        }
        return true;
    }

    /** 取无 scheme 地址里的 host（去端口、去路径、去 [ ]），判 loopback / 私网。
     *  loopback：localhost、127.0.0.0/8、::1；私网：10/8、172.16/12、192.168/16。
     *  其余 host（含单标签主机名、公网域名、公网 IP）一律不算本地。 */
    private static boolean isLocalOrPrivateHost(String u) {
        String host = u;
        if (host.startsWith("[")) {
            int close = host.indexOf(']');
            if (close < 0) return false;
            host = host.substring(1, close);
        } else {
            int cut = host.length();
            int colon = host.indexOf(':');
            if (colon >= 0 && colon < cut) cut = colon;
            int slash = host.indexOf('/');
            if (slash >= 0 && slash < cut) cut = slash;
            host = host.substring(0, cut);
        }
        if (host.equalsIgnoreCase("localhost") || host.equals("::1")) return true;
        String[] parts = host.split("\\.", -1);
        if (parts.length != 4) return false;
        int[] n = new int[4];
        for (int i = 0; i < 4; i++) {
            if (parts[i].isEmpty()) return false;
            try {
                n[i] = Integer.parseInt(parts[i]);
            } catch (NumberFormatException e) {
                return false;
            }
            if (n[i] < 0 || n[i] > 255) return false;
        }
        if (n[0] == 127) return true; // 127/8 loopback
        if (n[0] == 10) return true; // 10/8
        if (n[0] == 172 && n[1] >= 16 && n[1] <= 31) return true; // 172.16/12
        if (n[0] == 192 && n[1] == 168) return true; // 192.168/16
        return false;
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        // 1.0.96：普通正常显示，不强制全屏——不藏系统栏、不改挖孔模式、
        // 不设透明栏色，状态栏正常显示，WebView 按默认排在状态栏下面。
        UiHelper.applyTheme(this);
        setContentView(R.layout.activity_panel);
        // 1.0.98：状态栏跟随系统深浅。浅色模式下底色 #F5F5F7、图标深色，
        // 和面板顶部浅灰浑然一体、看得清（之前浅色图标贴浅色底上看不清）；
        // 深色模式下不改，保持系统默认深底+浅字。
        applyStatusBar();
        // A6-P2-6：返回键走系统返回分发器（API 33+），不再只靠已废弃的
        // onBackPressed()：全屏时先退全屏、否则 finish()。注意：框架
        // Activity 没有 AndroidX 的 getOnBackPressedDispatcher()（本工程
        // 无 Gradle、无 AndroidX，只有 android.jar），这里用框架等价物
        // getOnBackInvokedDispatcher()；API 33 以下没有分发器，仍走
        // 下面的 onBackPressed() 回退（预 API 33 的行为不变）。
        // 清单里 android:enableOnBackInvokedCallback="true" 让分发器
        // 在 33+ 上真正接管返回键。
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            backCallback = () -> {
                if (customView != null) {
                    hideCustomView();
                    return;
                }
                finish();
            };
            getOnBackInvokedDispatcher().registerOnBackInvokedCallback(0, backCallback);
        }

        String url = getIntent().getStringExtra("panel_url");
        if (url == null) url = "";
        panelUrl = url;
        panelUri = url.isEmpty() ? null : Uri.parse(url);

        webView = findViewById(R.id.panel_webview);
        // 1.0.98：WebView 底色先垫面板底色（A6-P2-5：跟随深浅的颜色资源，
        // 浅色 #F5F5F7、深色 #000000），页面加载前不露白；页面自身底色
        // 盖住它，深色/彩色页面不受影响。之前是无条件 0xFFF5F5F7，深色
        // 面板加载瞬间闪浅灰、透明区域常驻一块浅灰画布。
        webView.setBackgroundColor(getColor(R.color.panel_bg));
        // 1.0.96：不再手动按挖孔加 padding，WebView 按系统默认
        // fitsSystemWindows 排在状态栏下面，内容自然避开挖孔。
        if (url.isEmpty()) {
            toast("这个服务没有填面板地址");
            finish();
            return;
        }
        // 面板只开 http(s)：file:/javascript: 等地址不进 WebView。
        String lower = url.toLowerCase(java.util.Locale.ROOT);
        if (!lower.startsWith("http://") && !lower.startsWith("https://")) {
            toast("面板地址要以 http:// 或 https:// 开头");
            finish();
            return;
        }
        // 面板是 JS 写的（流量、代理组、连接都是前端渲染），不开 JS 和
        // DOM 存储跑不起来；同站链接留在本 WebView 里，非面板 origin 的
        // 链接走外部浏览器（见 shouldOverrideUrlLoading，A7-P2-16）。
        webView.getSettings().setJavaScriptEnabled(true);
        webView.getSettings().setDomStorageEnabled(true);
        // 面板只开 http(s)：本地文件/content 访问一律关掉，
        // 网页脚本摸不到 App 私有文件。
        webView.getSettings().setAllowFileAccess(false);
        webView.getSettings().setAllowContentAccess(false);
        webView.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                // A7-P2-16：非面板 origin 的 http(s) 链接走外部浏览器打开，
                // 面板内只留同站跳转。返回键行为不动（1.0.85 起返回即退出面板）。
                // J9-P2-8：非 http(s)（tel:/mailto: 等）不能返回 false 交给
                // WebView——它处理不了，会报 ERR_UNKNOWN_URL_SCHEME、主 frame
                // 错误页把面板顶掉；有处理程序就发 ACTION_VIEW，没处理程序才 toast。
                // 只有 WebView 真能处理的（scheme 为空的相对链接）才返回 false。
                if (request == null || request.getUrl() == null) return false;
                Uri link = request.getUrl();
                String scheme = link.getScheme();
                if (scheme == null) return false;
                if (!"http".equalsIgnoreCase(scheme) && !"https".equalsIgnoreCase(scheme)) {
                    try {
                        Intent intent = new Intent(Intent.ACTION_VIEW, link);
                        if (intent.resolveActivity(getPackageManager()) != null) {
                            startActivity(intent);
                        } else {
                            toast("没有能打开这个链接的应用");
                        }
                    } catch (Exception e) {
                        toast("打不开这个链接");
                    }
                    return true;
                }
                if (isSameOrigin(link)) return false; // 同站留在 WebView 里
                try {
                    startActivity(new Intent(Intent.ACTION_VIEW, link));
                } catch (Exception e) {
                    toast("打不开这个链接：没有能处理它的浏览器");
                }
                return true;
            }

            @Override
            public void onPageStarted(WebView view, String url, android.graphics.Bitmap favicon) {
                loadFailed = false; // 新一轮加载重新允许报一次错
            }

            @Override
            public void onReceivedError(WebView view, WebResourceRequest request,
                                        WebResourceError error) {
                // 只报主页面失败：子资源（图片/字体）失败不弹，避免刷屏。
                if (request != null && request.isForMainFrame() && !loadFailed) {
                    loadFailed = true;
                    toast("面板加载失败：服务没起或地址不通，检查后再试");
                }
            }

            @Override
            public void onPageFinished(WebView view, String url) {
                // 1.0.98：页面底色兜底，仅浅色模式。页面自身底色透明或纯白/
                // 近白（rgb 三通道都 >= 250）时才把 html/body 底色改成
                // #F5F5F7；深色模式、彩色背景一律不注，不碰布局、不用 !important。
                if (UiHelper.isNight(PanelActivity.this)) return;
                view.evaluateJavascript(
                        "(function(){function blank(c){if(!c)return true;"
                        + "if(c==='transparent')return true;"
                        + "var p=c.replace(/[^0-9.,]/g,'').split(',');"
                        + "if(p.length<3)return true;"
                        + "if(p.length>3&&parseFloat(p[3])===0)return true;"
                        + "return +p[0]>=250&&+p[1]>=250&&+p[2]>=250;}"
                        + "var b=getComputedStyle(document.body).backgroundColor;"
                        + "var h=getComputedStyle(document.documentElement).backgroundColor;"
                        + "if(blank(b)&&blank(h)){"
                        + "document.documentElement.style.background='#F5F5F7';"
                        + "document.body.style.background='#F5F5F7';}})();",
                        null);
            }
        });
        // 1.0.88：视频全屏承接。没有 WebChromeClient 时，HTML5 视频的
        // requestFullscreen 没人接，网页检测到全屏不可用就把全屏按钮置灰
        // （8080 影视面板就是这么灰掉的）；浏览器有完整 ChromeClient，
        // 所以同一个面板在浏览器里能全屏。
        webView.setWebChromeClient(new android.webkit.WebChromeClient() {
            @Override
            public void onShowCustomView(android.view.View view,
                                         CustomViewCallback callback) {
                if (view == null) {
                    if (callback != null) callback.onCustomViewHidden();
                    return;
                }
                if (customView != null) {
                    // 已在全屏，先让新请求自己收回去。
                    if (callback != null) callback.onCustomViewHidden();
                    return;
                }
                customView = view;
                customViewCallback = callback;
                // 全屏视图盖住整个窗口，WebView 先藏起来。
                android.view.ViewGroup decor =
                        (android.view.ViewGroup) getWindow().getDecorView();
                decor.addView(customView, new android.view.ViewGroup.LayoutParams(
                        android.view.ViewGroup.LayoutParams.MATCH_PARENT,
                        android.view.ViewGroup.LayoutParams.MATCH_PARENT));
                webView.setVisibility(android.view.View.GONE);
            }

            @Override
            public void onHideCustomView() {
                hideCustomView();
            }
        });
        // A7-P2-11：深浅切换重建时恢复 WebView 状态（滚动位置、表单、SPA 内路由），
        // 而不是无条件 loadUrl 重载。restoreState 失败时才回退到 loadUrl。
        if (savedInstanceState != null) {
            // restoreState 返回恢复出的 WebBackForwardList，失败时为 null。
            if (webView.restoreState(savedInstanceState) == null) webView.loadUrl(url);
        } else {
            webView.loadUrl(url);
        }
    }

    /** A7-P2-11：重建前保存 WebView 状态（onCreate 里 restoreState 配对使用）。 */
    @Override
    protected void onSaveInstanceState(Bundle outState) {
        super.onSaveInstanceState(outState);
        if (webView != null) webView.saveState(outState);
    }

    /** 同站判定（A7-P2-16）：scheme + host（大小写不敏感）+ 有效端口都相同
     *  才算面板 origin；-1 的端口按 scheme 默认端口（http 80 / https 443）折算。
     *  链接没有 host（如相对链接，正常情况下 getUrl 已是绝对地址）按同站处理。 */
    private boolean isSameOrigin(Uri link) {
        if (panelUri == null) return false;
        Uri panel = panelUri;
        if (panel.getScheme() == null || panel.getHost() == null || link.getHost() == null) return true;
        if (!panel.getScheme().equalsIgnoreCase(link.getScheme())) return false;
        if (!panel.getHost().equalsIgnoreCase(link.getHost())) return false;
        return effectivePort(panel) == effectivePort(link);
    }

    private static int effectivePort(Uri u) {
        int p = u.getPort();
        if (p != -1) return p;
        return "https".equalsIgnoreCase(u.getScheme()) ? 443 : 80;
    }

    /** 1.0.98：状态栏跟随系统深浅。浅色模式：底色 #F5F5F7（sing-box
     *  浅灰）+ 深色图标（浅色状态栏外观），导航栏同色；深色模式：
     *  什么都不做，保持系统默认。API 23 以下没有浅色状态栏功能，不设。
     *  getInsetsController() 包 try/catch（照 UiHelper.setupEdgeToEdge
     *  的做法）：取不到就退回旧写法，绝不闪退。 */
    private void applyStatusBar() {
        int nightMask = getResources().getConfiguration().uiMode
                & Configuration.UI_MODE_NIGHT_MASK;
        if (nightMask == Configuration.UI_MODE_NIGHT_YES) return; // 深色：保持默认
        int barColor = getColor(R.color.panel_bg);
        getWindow().setStatusBarColor(barColor);
        getWindow().setNavigationBarColor(barColor);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            try {
                WindowInsetsController controller = getWindow().getInsetsController();
                if (controller != null) {
                    // 状态栏与导航栏底色同为浅色，图标都要深色——
                    // 原来只设了状态栏，导航栏图标在浅底上是白的看不清。
                    int mask = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
                            | WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS;
                    controller.setSystemBarsAppearance(mask, mask);
                    return;
                }
            } catch (Exception e) {
                // 取不到 controller：掉到底下的旧写法，绝不抛出去。
            }
        }
        // minSdk 26，浅色状态栏/导航栏图标 API 恒可用。
        getWindow().getDecorView().setSystemUiVisibility(
                View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR
                        | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR);
    }

    /** 退出视频全屏（onHideCustomView / 返回键 / onDestroy 三处共用）：
     *  把全屏视图从窗口上拿掉，恢复 WebView，再通知网页全屏已关。 */
    private void hideCustomView() {
        if (customView == null) return;
        android.view.ViewGroup parent = (android.view.ViewGroup) customView.getParent();
        if (parent != null) parent.removeView(customView);
        customView = null;
        if (webView != null) webView.setVisibility(android.view.View.VISIBLE);
        if (customViewCallback != null) {
            customViewCallback.onCustomViewHidden();
            customViewCallback = null;
        }
    }

    @Override
    protected void onPause() {
        super.onPause();
        // 切后台就停 JS 计时器，省电。
        if (webView != null) {
            webView.onPause();
            webView.pauseTimers();
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        if (webView != null) {
            webView.onResume();
            webView.resumeTimers();
        }
    }

    @Override
    public void onBackPressed() {
        // 回退路径（A6-P2-6）：API 33 以下没有 OnBackInvokedDispatcher，
        // 33+ 上预测性返回没开时系统仍会调这里。33+ 且预测性返回已开时，
        // 返回走 onCreate 里注册的 backCallback，这里不会被调到。
        // 1.0.88：视频全屏时，返回先退全屏（恢复 WebView），再按一次才退面板。
        if (customView != null) {
            hideCustomView();
            return;
        }
        // 1.0.85 起：返回就是退出并杀掉面板，不在 WebView 里后退。
        finish();
    }

    @Override
    protected void onDestroy() {
        // A6-P2-6：反注册返回回调。
        if (backCallback != null) {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                try { getOnBackInvokedDispatcher().unregisterOnBackInvokedCallback(backCallback); } catch (Exception ignored) {}
            }
            backCallback = null;
        }
        // 1.0.88：先把可能还挂着的视频全屏视图清掉，再销毁 WebView。
        hideCustomView();
        // WebView 占内存，关页面时立即彻底销毁，别留着漏。
        if (webView != null) {
            webView.stopLoading();
            webView.setWebViewClient(null);
            webView.setWebChromeClient(null);
            webView.onPause();
            webView.pauseTimers();
            ViewGroup parent = (ViewGroup) webView.getParent();
            if (parent != null) parent.removeView(webView);
            webView.destroy();
            webView = null;
        }
        super.onDestroy();
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
