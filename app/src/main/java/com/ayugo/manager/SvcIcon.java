package com.ayugo.manager;

import android.content.Context;
import android.content.res.Configuration;

/** 服务图标（1.0.74 起，方案 A；1.0.130 起方向 A）：每个服务前面一个 44dp 圆角图标，右下角带状态小点。
 * 图标名存在服务配置里（Go 的 Service.Icon），""=自动按名字推断，"none"=不显示图标只留圆点，
 * "letter"=服务名首字母，其余是内置图标名。颜色按六组主色走，浅/深两套在 colors.xml 里。
 * 方向 A 渲染（tileView）：实色主色底 + 白字形；官方 logo 用淡底、不染色，原样显示品牌色；
 *  letter 是实色底 + 白首字母；停了的整块变灰。 */
public final class SvcIcon {
    private SvcIcon() {}

    // 顺序就是选择器的基础顺序，第一项 "" 是“自动”；1.0.130 起 96 个内置图标：
    // 5 个官方 logo + 54 个新分组图标 + 原有 37 个，最后是 "letter"、"none"。
    // 选择器本身按 CATEGORIES 分组展示，不直接按这个顺序平铺。
    public static final String[] NAMES = {
            "",
            // 官方（5）
            "singbox", "mihomo", "adguard", "substore", "magpie",
            // 透明代理（6）
            "tunnel", "proxy", "shieldglobe", "vpn", "dns", "globearrow",
            // 去广告（6）
            "block", "megablock", "shieldblock", "filter", "purify", "eyeoff",
            // 脚本（5）
            "code", "scroll", "gearplay", "scriptdoc", "termplay",
            // 网络安全（2）
            "fingerprint", "satellite",
            // 影音（4）
            "film", "tv", "podcast", "camera",
            // 游戏（3）
            "game", "dice", "trophy",
            // 家居物联（3）
            "bulb", "thermostat", "smartlock",
            // 健康（2）
            "heart", "run",
            // 财经（4）
            "wallet", "card", "chart", "coin",
            // 出行（4）
            "map", "compass", "plane", "car",
            // 工具（4）
            "calc", "hammer", "brush", "bug",
            // 文件（3）
            "note", "book", "doc",
            // 天气（3）
            "sun", "rain", "snow",
            // 社交购物（5）
            "user", "share", "cart", "gift", "tag",
            // 原有 37 个（1.0.76 起的内置图标，存量配置仍在用，保留）
            "globe", "wifi", "signal", "link", "shield", "server", "cloud", "radar", "key", "lock",
            "db", "folder", "drive", "archive", "dl", "upload",
            "chat", "mail", "bell", "phone",
            "music", "play", "image", "mic", "headphones",
            "term", "gear", "slider", "wrench", "chip", "battery", "clock",
            "spark", "robot", "star", "bookmark", "home",
            "letter", "none"};

    /** 选择器分组的展示顺序：官方在最前，通用在最后。 */
    public static final String[] CATEGORIES = {
            "官方", "透明代理", "去广告", "脚本", "网络安全", "影音", "游戏", "家居物联",
            "健康", "财经", "出行", "工具", "文件", "天气", "社交购物", "通用"};

    /** 图标名 → 所属分组（"" / "letter" / "none" 归“通用”）。 */
    public static String category(String icon) {
        if (icon == null) return "通用";
        switch (icon) {
            case "singbox": case "mihomo": case "adguard": case "substore": case "magpie":
                return "官方";
            case "tunnel": case "proxy": case "shieldglobe": case "vpn": case "dns": case "globearrow":
            case "globe": case "wifi": case "signal": case "link":
                return "透明代理";
            case "block": case "megablock": case "shieldblock": case "filter": case "purify": case "eyeoff":
                return "去广告";
            case "code": case "scroll": case "gearplay": case "scriptdoc": case "termplay":
            case "term":
                return "脚本";
            case "fingerprint": case "satellite":
            case "shield": case "radar": case "key": case "lock":
                return "网络安全";
            case "film": case "tv": case "podcast": case "camera":
            case "music": case "play": case "image": case "mic": case "headphones":
                return "影音";
            case "game": case "dice": case "trophy":
                return "游戏";
            case "bulb": case "thermostat": case "smartlock":
            case "home":
                return "家居物联";
            case "heart": case "run":
                return "健康";
            case "wallet": case "card": case "chart": case "coin":
                return "财经";
            case "map": case "compass": case "plane": case "car":
                return "出行";
            case "calc": case "hammer": case "brush": case "bug":
            case "server": case "dl": case "upload": case "bell":
            case "gear": case "slider": case "wrench": case "chip": case "battery": case "clock":
                return "工具";
            case "note": case "book": case "doc":
            case "cloud": case "db": case "folder": case "drive": case "archive": case "bookmark":
                return "文件";
            case "sun": case "rain": case "snow":
                return "天气";
            case "user": case "share": case "cart": case "gift": case "tag":
            case "chat": case "mail": case "phone":
                return "社交购物";
            default:
                return "通用";
        }
    }

    /** 是不是 5 个官方 logo 之一：官方 logo 不染色、不上实色底，原样显示品牌色。 */
    public static boolean isOfficial(String icon) {
        return "singbox".equals(icon) || "mihomo".equals(icon) || "adguard".equals(icon)
                || "substore".equals(icon) || "magpie".equals(icon);
    }

    // 六组主色：图标名 → 颜色组。
    private static String group(String icon) {
        switch (icon) {
            case "singbox": case "tunnel": case "proxy": case "shieldglobe": case "vpn":
            case "globearrow": case "satellite": case "plane": case "chart": case "doc":
            case "rain": case "snow": case "share":
            case "globe": case "shield": case "cloud": case "wifi": case "signal":
            case "image": case "clock": case "home": return "blue";
            case "adguard": case "block": case "megablock": case "shieldblock":
            case "heart": case "run": case "wallet": case "map":
            case "db": case "dl": case "upload": case "phone": case "battery": return "green";
            case "mihomo": case "code": case "scroll": case "scriptdoc": case "film": case "tv":
            case "brush": case "user": case "gift":
            case "chat": case "mail": case "play": case "headphones": case "bookmark": return "purple";
            case "substore": case "podcast": case "game": case "dice": case "trophy": case "bulb":
            case "coin": case "cart": case "book": case "bug": case "sun":
            case "music": case "folder": case "key": case "bell": case "star": return "orange";
            case "magpie": case "dns": case "filter": case "purify": case "termplay":
            case "fingerprint": case "thermostat": case "compass": case "tag":
            case "spark": case "radar": case "chip": case "robot": return "teal";
            default: return "gray";
        }
    }

    /** 存的值是 ""（自动）时按名字推断；已存的值原样用。 */
    public static String resolve(Models.Svc s) {
        if (s.icon != null && !s.icon.isEmpty()) return s.icon;
        String n = ((s.name == null ? "" : s.name) + " " + (s.id == null ? "" : s.id))
                .toLowerCase(java.util.Locale.US);
        if (n.contains("sing-box")) return "singbox";
        if (n.contains("clash")) return "globe";
        if (n.contains("mihomo")) return "mihomo";
        if (n.contains("adguard") || n.contains("adg")) return "adguard";
        if (n.contains("sub")) return "substore";
        if (n.contains("magpie")) return "magpie";
        if (n.contains("ayu")) return "chat";
        return "letter";
    }

    /** 任务图标（1.0.130 起）：""=自动（首字母），其余与服务同语义。 */
    public static String resolveTask(Models.Task t) {
        if (t.icon != null && !t.icon.isEmpty()) return t.icon;
        return "letter";
    }

    /** 内置图标名 → vector drawable（"letter"/"none"/"" 没有 drawable）。 */
    public static int drawable(String icon) {
        switch (icon) {
            case "singbox": return R.drawable.ic_svc_singbox;
            case "mihomo": return R.drawable.ic_svc_mihomo;
            case "adguard": return R.drawable.ic_svc_adguard;
            case "substore": return R.drawable.ic_svc_substore;
            case "magpie": return R.drawable.ic_svc_magpie;
            case "tunnel": return R.drawable.ic_svc_tunnel;
            case "proxy": return R.drawable.ic_svc_proxy;
            case "shieldglobe": return R.drawable.ic_svc_shieldglobe;
            case "vpn": return R.drawable.ic_svc_vpn;
            case "dns": return R.drawable.ic_svc_dns;
            case "globearrow": return R.drawable.ic_svc_globearrow;
            case "block": return R.drawable.ic_svc_block;
            case "megablock": return R.drawable.ic_svc_megablock;
            case "shieldblock": return R.drawable.ic_svc_shieldblock;
            case "filter": return R.drawable.ic_svc_filter;
            case "purify": return R.drawable.ic_svc_purify;
            case "eyeoff": return R.drawable.ic_svc_eyeoff;
            case "code": return R.drawable.ic_svc_code;
            case "scroll": return R.drawable.ic_svc_scroll;
            case "gearplay": return R.drawable.ic_svc_gearplay;
            case "scriptdoc": return R.drawable.ic_svc_scriptdoc;
            case "termplay": return R.drawable.ic_svc_termplay;
            case "fingerprint": return R.drawable.ic_svc_fingerprint;
            case "satellite": return R.drawable.ic_svc_satellite;
            case "film": return R.drawable.ic_svc_film;
            case "tv": return R.drawable.ic_svc_tv;
            case "podcast": return R.drawable.ic_svc_podcast;
            case "camera": return R.drawable.ic_svc_camera;
            case "game": return R.drawable.ic_svc_game;
            case "dice": return R.drawable.ic_svc_dice;
            case "trophy": return R.drawable.ic_svc_trophy;
            case "bulb": return R.drawable.ic_svc_bulb;
            case "thermostat": return R.drawable.ic_svc_thermostat;
            case "smartlock": return R.drawable.ic_svc_smartlock;
            case "heart": return R.drawable.ic_svc_heart;
            case "run": return R.drawable.ic_svc_run;
            case "wallet": return R.drawable.ic_svc_wallet;
            case "card": return R.drawable.ic_svc_card;
            case "chart": return R.drawable.ic_svc_chart;
            case "coin": return R.drawable.ic_svc_coin;
            case "map": return R.drawable.ic_svc_map;
            case "compass": return R.drawable.ic_svc_compass;
            case "plane": return R.drawable.ic_svc_plane;
            case "car": return R.drawable.ic_svc_car;
            case "calc": return R.drawable.ic_svc_calc;
            case "hammer": return R.drawable.ic_svc_hammer;
            case "brush": return R.drawable.ic_svc_brush;
            case "bug": return R.drawable.ic_svc_bug;
            case "note": return R.drawable.ic_svc_note;
            case "book": return R.drawable.ic_svc_book;
            case "doc": return R.drawable.ic_svc_doc;
            case "sun": return R.drawable.ic_svc_sun;
            case "rain": return R.drawable.ic_svc_rain;
            case "snow": return R.drawable.ic_svc_snow;
            case "user": return R.drawable.ic_svc_user;
            case "share": return R.drawable.ic_svc_share;
            case "cart": return R.drawable.ic_svc_cart;
            case "gift": return R.drawable.ic_svc_gift;
            case "tag": return R.drawable.ic_svc_tag;
            case "globe": return R.drawable.ic_svc_globe;
            case "wifi": return R.drawable.ic_svc_wifi;
            case "signal": return R.drawable.ic_svc_signal;
            case "link": return R.drawable.ic_svc_link;
            case "shield": return R.drawable.ic_svc_shield;
            case "server": return R.drawable.ic_svc_server;
            case "cloud": return R.drawable.ic_svc_cloud;
            case "radar": return R.drawable.ic_svc_radar;
            case "key": return R.drawable.ic_svc_key;
            case "lock": return R.drawable.ic_svc_lock;
            case "db": return R.drawable.ic_svc_db;
            case "folder": return R.drawable.ic_svc_folder;
            case "drive": return R.drawable.ic_svc_drive;
            case "archive": return R.drawable.ic_svc_archive;
            case "dl": return R.drawable.ic_svc_dl;
            case "upload": return R.drawable.ic_svc_upload;
            case "chat": return R.drawable.ic_svc_chat;
            case "mail": return R.drawable.ic_svc_mail;
            case "bell": return R.drawable.ic_svc_bell;
            case "phone": return R.drawable.ic_svc_phone;
            case "music": return R.drawable.ic_svc_music;
            case "play": return R.drawable.ic_svc_play;
            case "image": return R.drawable.ic_svc_image;
            case "mic": return R.drawable.ic_svc_mic;
            case "headphones": return R.drawable.ic_svc_headphones;
            case "term": return R.drawable.ic_svc_term;
            case "gear": return R.drawable.ic_svc_gear;
            case "slider": return R.drawable.ic_svc_slider;
            case "wrench": return R.drawable.ic_svc_wrench;
            case "chip": return R.drawable.ic_svc_chip;
            case "battery": return R.drawable.ic_svc_battery;
            case "clock": return R.drawable.ic_svc_clock;
            case "spark": return R.drawable.ic_svc_spark;
            case "robot": return R.drawable.ic_svc_robot;
            case "star": return R.drawable.ic_svc_star;
            case "bookmark": return R.drawable.ic_svc_bookmark;
            case "home": return R.drawable.ic_svc_home;
            default: return 0;
        }
    }

    /** 图标主色（tint）资源。深色模式下 values-night 里的提亮主色自动生效，不写死色值。 */
    public static int tintRes(String icon) {
        switch (group(icon)) {
            case "blue": return R.color.svc_tint_blue;
            case "green": return R.color.svc_tint_green;
            case "purple": return R.color.svc_tint_purple;
            case "orange": return R.color.svc_tint_orange;
            case "teal": return R.color.svc_tint_teal;
            default: return R.color.svc_tint_gray;
        }
    }

    /** 图标圆角底色资源（淡底；方向 A 里只给官方 logo 用，普通图标改用实色 tint 当底）。 */
    public static int bgRes(String icon) {
        switch (group(icon)) {
            case "blue": return R.color.svc_bg_blue;
            case "green": return R.color.svc_bg_green;
            case "purple": return R.color.svc_bg_purple;
            case "orange": return R.color.svc_bg_orange;
            case "teal": return R.color.svc_bg_teal;
            default: return R.color.svc_bg_gray;
        }
    }

    /** 首字符大写：用 codePointAt 取完整码点（A6-P2-8：emoji 开头的名字
     * 用 charAt(0) 只取到高代理项，画出来是孤 surrogate）。空串返回 ""。 */
    public static String firstUpper(String n) {
        if (n == null || n.isEmpty()) return "";
        int cp = n.codePointAt(0);
        return new String(Character.toChars(Character.toUpperCase(cp)));
    }

    /** 名字对应的首字母（空名返回 "?"）。 */
    public static String letterFor(String name) {
        String n = name == null ? "" : name.trim();
        if (n.isEmpty()) return "?";
        return firstUpper(n);
    }

    /** 首字母：服务名第一个字符，大写。 */
    public static String letter(Models.Svc s) {
        String n = s.name == null ? "" : s.name.trim();
        if (n.isEmpty()) n = s.id == null ? "" : s.id.trim();
        return letterFor(n);
    }

    /** 首字母的底色：按名字哈希在六组主色里轮着取，同一个服务每次都是一种颜色。 */
    public static int letterColor(Context ctx, Models.Svc s) {
        return letterColor(ctx, s.name == null ? "" : s.name);
    }

    /** 同上，按名字字符串算（任务、选择器预览共用）。 */
    public static int letterColor(Context ctx, String name) {
        String n = name == null ? "" : name;
        int h = n.hashCode() & 0x7fffffff; // J-P1-4：Math.abs(MIN_VALUE) 仍是负数，会让 groups[负数] 越界
        String[] groups = {"blue", "green", "purple", "orange", "teal", "gray"};
        String g = groups[h % groups.length];
        int res;
        switch (g) {
            case "blue": res = R.color.svc_tint_blue; break;
            case "green": res = R.color.svc_tint_green; break;
            case "purple": res = R.color.svc_tint_purple; break;
            case "orange": res = R.color.svc_tint_orange; break;
            case "teal": res = R.color.svc_tint_teal; break;
            default: res = R.color.svc_tint_gray; break;
        }
        return ctx.getColor(res);
    }

    /** 方向 A 图标块（1.0.130 起，服务列表 / 任务列表 / 选择器三处共用）：
     *  普通图标：实色主色底（svc_tint_*，深色模式自动取 values-night 的提亮色）+ 白字形；
     *  官方 logo：淡底（svc_bg_*）+ 不染色，品牌色原样显示；
     *  "letter"：实色底（按名字哈希取主色）+ 白首字母；
     *  "none"：返回一个同尺寸空块（只占位）；
     *  active=false（停用/未运行）时整块变灰。
     *  name 只用于 letter 的字和底色，其余图标可传 ""。返回的 FrameLayout 自带
     *  sizeDp×sizeDp 的 LayoutParams，调用方要加边距时再换一套 LayoutParams。 */
    public static android.view.View tileView(Context ctx, String icon, String name,
                                             int sizeDp, boolean active) {
        android.widget.FrameLayout f = new android.widget.FrameLayout(ctx);
        int px = dp(ctx, sizeDp);
        f.setLayoutParams(new android.view.ViewGroup.LayoutParams(px, px));
        if (icon == null || "none".equals(icon)) return f;
        android.graphics.drawable.GradientDrawable bg = new android.graphics.drawable.GradientDrawable();
        bg.setCornerRadius(dp(ctx, Math.round(sizeDp * 0.3f)));
        if ("letter".equals(icon)) {
            bg.setColor(active ? letterColor(ctx, name) : ctx.getColor(R.color.dot_stopped));
            f.setBackground(bg);
            android.widget.TextView tv = new android.widget.TextView(ctx);
            tv.setText(letterFor(name));
            tv.setTextSize(20);
            tv.setTypeface(null, android.graphics.Typeface.BOLD);
            tv.setTextColor(0xffffffff);
            tv.setGravity(android.view.Gravity.CENTER);
            tv.setLayoutParams(new android.widget.FrameLayout.LayoutParams(
                    android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                    android.widget.FrameLayout.LayoutParams.MATCH_PARENT));
            f.addView(tv);
            return f;
        }
        int d = drawable(icon);
        if (d == 0) return f; // 未知图标：空块，调用方先回退到 letter 再调这里
        if (isOfficial(icon)) {
            // 1.0.130：magpie 是黑鸟 logo，深色下 svc_bg_teal（#173a3a）对比太低看不清，
            // 深色模式只给它用浅色淡青底（= 浅色模式的 svc_bg_teal #e3f5f5），logo 本身不动。
            // 其余 4 个官方 logo 在深色底上没问题，不动。
            int bgColor;
            if (active && "magpie".equals(icon) && isNight(ctx)) {
                bgColor = 0xFFE3F5F5;
            } else {
                bgColor = active ? ctx.getColor(bgRes(icon))
                        : ctx.getColor(R.color.svc_icon_stopped_bg);
            }
            bg.setColor(bgColor);
            f.setBackground(bg);
            android.widget.ImageView iv = new android.widget.ImageView(ctx);
            iv.setImageResource(d);
            if (!active) {
                iv.setColorFilter(ctx.getColor(R.color.dot_stopped),
                        android.graphics.PorterDuff.Mode.SRC_IN);
            }
            int pad = dp(ctx, 9);
            iv.setPadding(pad, pad, pad, pad);
            iv.setLayoutParams(new android.widget.FrameLayout.LayoutParams(
                    android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                    android.widget.FrameLayout.LayoutParams.MATCH_PARENT));
            f.addView(iv);
            return f;
        }
        bg.setColor(active ? ctx.getColor(tintRes(icon))
                : ctx.getColor(R.color.svc_icon_stopped_bg));
        f.setBackground(bg);
        android.widget.ImageView iv = new android.widget.ImageView(ctx);
        iv.setImageResource(d);
        iv.setColorFilter(active ? 0xffffffff : ctx.getColor(R.color.dot_stopped),
                android.graphics.PorterDuff.Mode.SRC_IN);
        int pad = dp(ctx, 9);
        iv.setPadding(pad, pad, pad, pad);
        iv.setLayoutParams(new android.widget.FrameLayout.LayoutParams(
                android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
                android.widget.FrameLayout.LayoutParams.MATCH_PARENT));
        f.addView(iv);
        return f;
    }

    /** 是否深色模式（1.0.130：magpie 深色底对比修正用）。 */
    private static boolean isNight(Context ctx) {
        return (ctx.getResources().getConfiguration().uiMode
                & Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES;
    }

    private static int dp(Context ctx, float v) {
        return Math.round(v * ctx.getResources().getDisplayMetrics().density);
    }
}
