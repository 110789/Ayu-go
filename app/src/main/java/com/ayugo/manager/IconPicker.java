package com.ayugo.manager;

import android.app.Activity;
import android.app.AlertDialog;
import android.widget.FrameLayout;
import android.widget.GridLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

/** 图标网格选择器（1.0.130 起，替代原来横滑一排的选择器）：5 列网格，按
 *  SvcIcon.CATEGORIES 分组、每组一个小标题，官方组在最前。服务（AddServiceActivity）
 *  和任务（AddTaskActivity）共用同一个组件。图标块本身按方向 A 渲染
 *  （SvcIcon.tileView：实色底 + 白字形，官方 logo 淡底不染色）。 */
public final class IconPicker {
    private IconPicker() {}

    public interface OnPick {
        void onPick(String icon);
    }

    /** 弹出选择对话框。currentIcon 是当前选中的图标名（""=自动）；letterName 是
     *  服务/任务名，用于 "letter" 首字母块的字和底色；点选后先调 onPick 再关对话框。 */
    public static void show(Activity activity, String currentIcon, String letterName, OnPick cb) {
        if (activity == null || cb == null || activity.isFinishing() || activity.isDestroyed()) return;
        final String cur = currentIcon == null ? "" : currentIcon;
        final String name = letterName == null ? "" : letterName;
        // 对话框造出来之后才有关闭方法，格子点击要调它，先用数组占位。
        final AlertDialog[] dlgRef = new AlertDialog[1];

        LinearLayout root = new LinearLayout(activity);
        root.setOrientation(LinearLayout.VERTICAL);
        int pad = dp(activity, 16);
        root.setPadding(pad, dp(activity, 8), pad, pad);

        // 一次遍历按组分桶（原来每组都扫一遍 NAMES，16 组 × 99 个图标）。
        java.util.Map<String, java.util.List<String>> byCat = new java.util.HashMap<>();
        for (String n : SvcIcon.NAMES) {
            byCat.computeIfAbsent(SvcIcon.category(n), k -> new java.util.ArrayList<>()).add(n);
        }
        for (String cat : SvcIcon.CATEGORIES) {
            java.util.List<String> icons = byCat.get(cat);
            if (icons == null || icons.isEmpty()) continue;

            TextView header = new TextView(activity);
            header.setText(cat);
            header.setTextSize(14);
            header.setTypeface(null, android.graphics.Typeface.BOLD);
            header.setTextColor(activity.getColor(R.color.text_secondary));
            LinearLayout.LayoutParams hp = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
            hp.topMargin = dp(activity, 14);
            hp.bottomMargin = dp(activity, 6);
            header.setLayoutParams(hp);
            root.addView(header);

            GridLayout grid = new GridLayout(activity);
            grid.setColumnCount(5);
            grid.setUseDefaultMargins(false);
            for (String icon : icons) {
                grid.addView(cell(activity, icon, name, icon.equals(cur), () -> {
                    cb.onPick(icon);
                    if (dlgRef[0] != null) dlgRef[0].dismiss();
                }));
            }
            root.addView(grid);
        }

        ScrollView scroll = new ScrollView(activity);
        scroll.addView(root);
        AlertDialog dlg = new AlertDialog.Builder(activity)
                .setTitle("选择图标")
                .setView(scroll)
                .setNegativeButton("取消", null)
                .create();
        dlgRef[0] = dlg;
        UiHelper.showSolidDialog(dlg);
    }

    /** 一个 52dp 的格子：48dp 图标块居中，选中时一圈 2dp 蓝描边，未选 1dp 淡描边。 */
    private static android.view.View cell(Activity activity, String icon, String name,
                                          boolean selected, Runnable onTap) {
        FrameLayout cell = new FrameLayout(activity);
        GridLayout.LayoutParams lp = new GridLayout.LayoutParams();
        lp.width = dp(activity, 52);
        lp.height = dp(activity, 52);
        lp.setMargins(dp(activity, 3), dp(activity, 3), dp(activity, 3), dp(activity, 3));
        cell.setLayoutParams(lp);
        cell.setTag(icon);

        android.graphics.drawable.GradientDrawable ring =
                new android.graphics.drawable.GradientDrawable();
        ring.setCornerRadius(dp(activity, 15));
        ring.setColor(0x00000000);
        ring.setStroke(selected ? dp(activity, 2) : dp(activity, 1),
                activity.getColor(selected ? R.color.brand_blue : R.color.pill_border));
        cell.setBackground(ring);

        android.view.View inner;
        if ("".equals(icon) || "none".equals(icon)) {
            TextView tv = new TextView(activity);
            tv.setText("".equals(icon) ? "自动" : "无");
            tv.setTextSize(14);
            tv.setTypeface(null, android.graphics.Typeface.BOLD);
            tv.setTextColor(activity.getColor(R.color.text_secondary));
            tv.setGravity(android.view.Gravity.CENTER);
            inner = tv;
        } else {
            inner = SvcIcon.tileView(activity, icon, name, 48, true);
        }
        FrameLayout.LayoutParams ip = new FrameLayout.LayoutParams(dp(activity, 48), dp(activity, 48));
        ip.gravity = android.view.Gravity.CENTER;
        inner.setLayoutParams(ip);
        cell.addView(inner);
        cell.setOnClickListener(v -> onTap.run());
        return cell;
    }

    private static int dp(Activity a, float v) {
        return Math.round(v * a.getResources().getDisplayMetrics().density);
    }
}
