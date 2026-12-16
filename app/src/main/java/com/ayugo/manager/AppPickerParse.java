package com.ayugo.manager;

import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;

/** pm list packages 输出解析（纯 Java，无 Android 依赖，可单测）。
 * 1.0.185：应用选择器改走 root 通道 pm list，不再用
 * queryIntentActivities/getInstalledApplications 批量 binder
 * 查询——应用很多时批量查询可能抛 Error 级异常或进程被系统
 * 杀，表现为选择页打开后自动返回上一层。 */
final class AppPickerParse {
    private AppPickerParse() {}

    /** 解析 pm list 输出为去重包名表：处理 package: 前缀、空行、
     * 重复包名、自身包名、尾部空白与 \r。out 为 null 返回空表。 */
    static List<String> parsePmList(String out, String selfPkg) {
        LinkedHashSet<String> seen = new LinkedHashSet<>();
        if (out != null) {
            for (String line : out.split("\n")) {
                String pkg = line.trim();
                if (pkg.startsWith("package:")) pkg = pkg.substring(8).trim();
                if (pkg.isEmpty()) continue;
                if (selfPkg != null && pkg.equals(selfPkg)) continue;
                // 包名只允许字母数字点下划线，混进来的报错行直接丢。
                if (!pkg.matches("[A-Za-z0-9_.]+")) continue;
                seen.add(pkg);
            }
        }
        return new ArrayList<>(seen);
    }
}
