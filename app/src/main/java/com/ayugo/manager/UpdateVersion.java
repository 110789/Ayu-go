package com.ayugo.manager;

/** 在线更新的版本比较与下载地址解析（1.0.218 从 MainActivity 原样抽出，逻辑未改）。 */
final class UpdateVersion {
    private UpdateVersion() {}

    /** 从 releases/latest 的 assets 里找 Ayu-go-native.apk 的下载地址；
     *  找不到返回 ""（调用方退回 [查看]，不当作可下载的更新）。 */
    static String apkAssetUrl(org.json.JSONObject latest) {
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


    /** 版本号比较：tag 是否比 cur 新（点分数字逐段比；后缀如 -beta 先去掉；段数不同按 0 补齐）。 */
    static boolean isNewerVersion(String tag, String cur) {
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

    static int parseVersionPart(String s) {
        try { return Integer.parseInt(s); } catch (Exception e) { return 0; }
    }

}
