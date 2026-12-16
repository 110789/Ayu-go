package com.ayugo.manager;

/** 应用模板启动命令生成（纯逻辑，可单测）。 */
public final class AppCmdGen {
    private AppCmdGen() {}

    /** 打开后回桌面：确定性拉起主 Activity 后回桌面，必然闪
     *  一下界面。不用 monkey：monkey 带伪随机事件，可能误触
     *  界面元素产生副作用（1.0.196，用户真机自动旋转被打开）。 */
    private static String launchCmd(String pkg) {
        if (pkg == null) pkg = "";
        return "cmd activity start -a android.intent.action.MAIN -c android.intent.category.LAUNCHER -p " + pkg;
    }

    public static String homeCmd(String pkg) {
        return launchCmd(pkg) + "; sleep 1; input keyevent 3";
    }

    public static String foregroundCmd(String pkg) {
        return launchCmd(pkg);
    }

    /** 服务入口：直接拉前台服务，不弹界面。类名可写 .PlayerService
     *  或完整类名 com.ayu.music.PlayerService。 */
    public static String serviceCmd(String pkg, String serviceClass) {
        String cls = serviceClass == null ? "" : serviceClass.trim();
        if (pkg == null || pkg.isEmpty() || cls.isEmpty()) return "";
        return "cmd activity start-foreground-service -n " + pkg + "/" + cls;
    }

    public static boolean isTemplateCmd(String cmd, String pkg, String serviceClass) {
        if (cmd == null) cmd = "";
        if (pkg == null) pkg = "";
        return cmd.isEmpty()
                || cmd.equals(homeCmd(pkg))
                || cmd.equals(foregroundCmd(pkg))
                || cmd.equals(serviceCmd(pkg, serviceClass))
                // 旧 monkey 模板也认，切换模式/保存时覆盖成新写法
                || cmd.equals("monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1; sleep 2; input keyevent 3")
                || cmd.equals("monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1; sleep 1; input keyevent 3")
                || cmd.equals("monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1");
    }
}
