package com.ayugo.manager;

import android.content.Context;

/** 服务图标（1.0.74 起，方案 A）：每个服务前面一个 44dp 圆角图标，右下角带状态小点。
 * 图标名存在服务配置里（Go 的 Service.Icon），""=自动按名字推断，"none"=不显示图标只留圆点，
 * "letter"=服务名首字母，其余是 12 个内置图标名。颜色按六组主色走，浅/深两套在 colors.xml 里。 */
public final class SvcIcon {
    private SvcIcon() {}

    // 顺序就是编辑页选择器的顺序，第一项 "" 是“自动”；1.0.76 起扩到 37 个内置图标。
    public static final String[] NAMES = {
            "",
            "globe", "wifi", "signal", "link", "shield", "server", "cloud", "radar", "key", "lock",
            "db", "folder", "drive", "archive", "dl", "upload",
            "chat", "mail", "bell", "phone",
            "music", "play", "image", "mic", "headphones",
            "term", "gear", "slider", "wrench", "chip", "battery", "clock",
            "spark", "robot", "star", "bookmark", "home",
            "letter", "none"};

    // 六组主色：图标名 → 颜色组。
    private static String group(String icon) {
        switch (icon) {
            case "globe": case "shield": case "cloud": case "wifi": case "signal":
            case "image": case "clock": case "home": return "blue";
            case "db": case "dl": case "upload": case "phone": case "battery": return "green";
            case "chat": case "mail": case "play": case "headphones": case "bookmark": return "purple";
            case "music": case "folder": case "key": case "bell": case "star": return "orange";
            case "spark": case "radar": case "chip": case "robot": return "teal";
            default: return "gray";
        }
    }

    /** 存的值是 ""（自动）时按名字推断；已存的值原样用。 */
    public static String resolve(Models.Svc s) {
        if (s.icon != null && !s.icon.isEmpty()) return s.icon;
        String n = ((s.name == null ? "" : s.name) + " " + (s.id == null ? "" : s.id))
                .toLowerCase(java.util.Locale.US);
        if (n.contains("sing-box") || n.contains("clash")) return "globe";
        if (n.contains("mihomo")) return "spark";
        if (n.contains("sub")) return "db";
        if (n.contains("ayu")) return "chat";
        if (n.contains("magpie")) return "music";
        return "letter";
    }

    /** 内置图标名 → vector drawable（"letter"/"none"/"" 没有 drawable）。 */
    public static int drawable(String icon) {
        switch (icon) {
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

    /** 图标主色（tint）资源。 */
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

    /** 图标圆角底色资源。 */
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

    /** 首字母：服务名第一个字符，大写。 */
    public static String letter(Models.Svc s) {
        String n = s.name == null ? "" : s.name.trim();
        if (n.isEmpty()) n = s.id == null ? "" : s.id.trim();
        if (n.isEmpty()) return "?";
        return firstUpper(n);
    }

    /** 首字母的底色：按名字哈希在六组主色里轮着取，同一个服务每次都是一种颜色。 */
    public static int letterColor(Context ctx, Models.Svc s) {
        String n = s.name == null ? "" : s.name;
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
}
