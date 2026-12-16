package com.ayugo.manager;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.LinearGradient;
import android.graphics.Paint;
import android.graphics.RadialGradient;
import android.graphics.Shader;
import android.util.AttributeSet;
import android.view.View;

/** 缓慢漂移的彩色光斑背景（1.0.61 起）。
 * 底是三段线性渐变，上面 3 个径向光斑沿正弦轨迹缓慢漂移（一个来回约 100 秒），
 * 玻璃卡片有东西可折射。只画几个渐变，走硬件层，不做实时模糊，开销很小。
 * 颜色从资源取（values / values-night 各一套），跟随系统深浅。
 * 为省电用 5fps 的 ticker 推进，漂移很慢，5fps 足够平滑。 */
public class DriftingSpotsView extends View {
    private final Paint paint = new Paint(Paint.ANTI_ALIAS_FLAG);

    // 光斑：基础位置（相对宽高）、漂移幅度（相对宽高）、相位、半径（dp）
    private static class Blob {
        final float cx, cy, ampX, ampY, phase, radiusDp;
        final int color;
        Blob(float cx, float cy, float ampX, float ampY, float phase, float radiusDp, int color) {
            this.cx = cx; this.cy = cy; this.ampX = ampX; this.ampY = ampY;
            this.phase = phase; this.radiusDp = radiusDp; this.color = color;
        }
    }

    private Blob[] blobs;
    // 每个光斑一份预建 RadialGradient（圆心在原点），每帧只平移
    // shader 矩阵，不再每帧新建 3 个渐变 + 两个数组。
    private RadialGradient[] blobGradients;
    private final android.graphics.Matrix blobMatrix = new android.graphics.Matrix();
    private boolean blobsVisible = true; // 光斑全透明时为 false，ticker 不启动
    private LinearGradient baseGradient;
    private float t = 0f; // 0..1，一个来回
    private int viewW, viewH;

    private final Runnable ticker = new Runnable() {
        @Override public void run() {
            // J9-P2-7：窗口不可见时不再重排——ticker 只在可见时跑，
            // 后台/面板/编辑页不再每 200ms 醒一次做零有用功。
            // （A6-P2-4 只去掉了不可见时的绘制，没去掉唤醒本身。）
            if (getWindowVisibility() != View.VISIBLE || !isShown()) {
                tickerRunning = false;
                return;
            }
            t += 0.002f;
            if (t >= 1f) t -= 1f;
            invalidate();
            postDelayed(this, 200);
        }
    };
    // J9-P2-7：ticker 是不是在跑（防 onAttachedToWindow 与
    // onWindowVisibilityChanged 重复起、停后残留的重排）。
    private boolean tickerRunning = false;

    /** J9-P2-7：起 ticker——已在跑或光斑全透明时不重复起。 */
    private void startTicker() {
        if (tickerRunning || !blobsVisible) return;
        tickerRunning = true;
        post(ticker);
    }

    /** J9-P2-7：停 ticker——正在跑的移除，跑着的回调下次进来见 flag 已停也不重排。 */
    private void stopTicker() {
        tickerRunning = false;
        removeCallbacks(ticker);
    }

    public DriftingSpotsView(Context context, AttributeSet attrs) {
        super(context, attrs);
        init(context);
    }

    private void init(Context context) {
        setLayerType(LAYER_TYPE_HARDWARE, null);
        // 基础位置照原来静态 bg_gradient 的三处光斑：左上、右中、左下。
        blobs = new Blob[] {
            new Blob(0.12f, 0.04f, 0.10f, 0.07f, 0.00f, 230f,
                    context.getColor(R.color.blob_a)),
            new Blob(0.98f, 0.42f, 0.09f, 0.10f, 0.33f, 220f,
                    context.getColor(R.color.blob_b)),
            new Blob(0.08f, 0.92f, 0.10f, 0.06f, 0.66f, 210f,
                    context.getColor(R.color.blob_c)),
        };
        // 光斑全透明时（浅色 values 里是 #00000000）什么也画不出来，
        // 就别每 200ms 起来空转一趟、每帧新建 3 个 RadialGradient。
        blobsVisible = false;
        for (Blob b : blobs) {
            if (android.graphics.Color.alpha(b.color) > 0) { blobsVisible = true; break; }
        }
        if (blobsVisible) {
            float density = context.getResources().getDisplayMetrics().density;
            blobGradients = new RadialGradient[blobs.length];
            for (int i = 0; i < blobs.length; i++) {
                blobGradients[i] = new RadialGradient(0, 0, blobs[i].radiusDp * density,
                        new int[] {blobs[i].color, 0x00000000},
                        new float[] {0f, 1f},
                        Shader.TileMode.CLAMP);
            }
        }
    }

    @Override
    protected void onSizeChanged(int w, int h, int oldw, int oldh) {
        super.onSizeChanged(w, h, oldw, oldh);
        viewW = w;
        viewH = h;
        if (w > 0 && h > 0) {
            Context ctx = getContext();
            baseGradient = new LinearGradient(0, 0, 0, h,
                    new int[] {
                        ctx.getColor(R.color.gradient_top),
                        ctx.getColor(R.color.gradient_mid),
                        ctx.getColor(R.color.gradient_bottom),
                    },
                    new float[] {0f, 0.5f, 1f},
                    Shader.TileMode.CLAMP);
        }
    }

    @Override
    protected void onAttachedToWindow() {
        super.onAttachedToWindow();
        startTicker();
    }

    @Override
    protected void onDetachedFromWindow() {
        super.onDetachedFromWindow();
        stopTicker(); // 兜底：detach 时一定停掉
    }

    /** J9-P2-7：窗口离开 VISIBLE 就停 ticker，回来再起——别在后台/
     *  面板/编辑页还每 200ms 醒一次。 */
    @Override
    protected void onWindowVisibilityChanged(int visibility) {
        super.onWindowVisibilityChanged(visibility);
        if (visibility == View.VISIBLE) {
            startTicker();
        } else {
            stopTicker();
        }
    }

    @Override
    protected void onVisibilityChanged(View changedView, int visibility) {
        super.onVisibilityChanged(changedView, visibility);
        if (visibility == View.VISIBLE) startTicker(); else stopTicker();
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        if (viewW <= 0 || viewH <= 0) return;
        // 底：三段线性渐变
        if (baseGradient != null) {
            paint.setShader(baseGradient);
            canvas.drawRect(0, 0, viewW, viewH, paint);
        }
        // 3 个光斑：正弦漂移，中心亮、边缘透明（径向渐变本身就是模糊的）
        if (blobsVisible && blobGradients != null) {
            float density = getResources().getDisplayMetrics().density;
            double twoPi = Math.PI * 2;
            for (int i = 0; i < blobs.length; i++) {
                Blob b = blobs[i];
                float x = (b.cx + b.ampX * (float) Math.sin(twoPi * (t + b.phase))) * viewW;
                float y = (b.cy + b.ampY * (float) Math.cos(twoPi * (t * 0.9f + b.phase))) * viewH;
                blobMatrix.setTranslate(x, y);
                blobGradients[i].setLocalMatrix(blobMatrix);
                paint.setShader(blobGradients[i]);
                canvas.drawCircle(x, y, b.radiusDp * density, paint);
            }
        }
        paint.setShader(null);
    }
}
