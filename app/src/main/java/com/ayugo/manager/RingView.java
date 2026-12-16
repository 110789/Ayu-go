package com.ayugo.manager;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.RectF;
import android.util.AttributeSet;
import android.view.View;

/** 顶栏状态圆环（1.0.72 起，按用户发的图）：底圈 + 按运行数/总数画的蓝弧 + 中间的勾。
 * 弧长 = 运行中服务数 / 服务总数；守护进程没在跑时只画底圈、不画弧和勾。
 * 勾的形状照预览里的 SVG（圆心 60,60、点 (-18,+2)(-5,+15)(+20,-12)，半径 52 时）。 */
public class RingView extends View {
    private final Paint paint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF arcRect = new RectF();
    private float fraction = 0f; // 0..1，蓝弧占圆的比例
    private boolean showCheck = true;
    // 1.0.138：绿色模式——KSU 状态卡右下角的大勾圆圈：圆弧 + 勾都用 KSU 绿
    //（check_green），底圈用淡绿（check_green_track）；默认仍是原来的蓝。
    private boolean green = false;
    // 颜色/密度构造时取一次缓存：onDraw 不再每帧查资源。
    // 深浅切换会重建 Activity（uiMode 不在 configChanges 里），缓存不会过期。
    private final int colorTrack, colorArc, colorCheck;
    private final int colorGreenTrack, colorGreen;
    private final float density;

    /** 绿色模式开关（状态卡在跑时用绿勾圆圈，不在跑时整个 RingView 直接 GONE）。 */
    public void setGreen(boolean green) {
        if (this.green == green) return;
        this.green = green;
        invalidate();
    }

    public RingView(Context context, AttributeSet attrs) {
        super(context, attrs);
        colorTrack = context.getColor(R.color.ring_track);
        colorArc = context.getColor(R.color.ring_arc);
        colorCheck = context.getColor(R.color.ring_check);
        colorGreenTrack = context.getColor(R.color.check_green_track);
        colorGreen = context.getColor(R.color.check_green);
        density = context.getResources().getDisplayMetrics().density;
    }

    /** fraction：蓝弧占圆的比例（0..1）；showCheck：画不画中间的勾。 */
    public void setProgress(float fraction, boolean showCheck) {
        float f = Float.isNaN(fraction) ? 0f : Math.max(0f, Math.min(1f, fraction));
        if (this.fraction == f && this.showCheck == showCheck) return;
        this.fraction = f;
        this.showCheck = showCheck;
        invalidate();
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        float w = getWidth(), h = getHeight();
        if (w <= 0 || h <= 0) return;
        float cx = w / 2f, cy = h / 2f;
        float sw = dp(11);
        float r = Math.min(w, h) / 2f - sw / 2f - dp(1);
        paint.setStyle(Paint.Style.STROKE);
        paint.setStrokeCap(Paint.Cap.ROUND);
        // 底圈
        paint.setStrokeWidth(sw);
        paint.setColor(green ? colorGreenTrack : colorTrack);
        canvas.drawCircle(cx, cy, r, paint);
        // 蓝弧：从顶部顺时针（绿色模式下是绿弧；fraction=1 时整圈都是弧色，底圈看不见）
        if (fraction > 0f) {
            paint.setColor(green ? colorGreen : colorArc);
            arcRect.set(cx - r, cy - r, cx + r, cy + r);
            canvas.drawArc(arcRect, -90f, fraction * 360f, false, paint);
        }
        // 勾
        if (showCheck) {
            paint.setColor(green ? colorGreen : colorCheck);
            paint.setStrokeWidth(dp(8));
            float k = r / 52f;
            float x1 = cx - 18f * k, y1 = cy + 2f * k;
            float x2 = cx - 5f * k, y2 = cy + 15f * k;
            float x3 = cx + 20f * k, y3 = cy - 12f * k;
            canvas.drawLine(x1, y1, x2, y2, paint);
            canvas.drawLine(x2, y2, x3, y3, paint);
        }
    }

    private float dp(float v) {
        return v * density;
    }
}
