package com.ayugo.manager;

import android.app.Activity;
import android.os.Bundle;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONObject;

/**
 * 守护调参：注意守护进程的 svc.tune 是整份替换（含 env），所以保存时把原有 env 原样带回去。
 */
public class TuneActivity extends Activity {

    private String id;
    private String envJson = "[]";
    private String stopSignal = "";
    private CheckBox cbRestart;
    private EditText etMax, etBackoff, etStable, etStopTimeout, etStartDelay;
    private Button btnSave;
    private boolean saving = false; // J9-P2-6：连点调参“保存”会发两次 svc.tune（同 AddServiceActivity 的 guard）

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        UiHelper.applyTheme(this);
        setContentView(R.layout.activity_tune);
        UiHelper.setupEdgeToEdge(this);
        UiHelper.applyInsets(findViewById(R.id.root_layout));


        id = getIntent().getStringExtra("id");
        envJson = getIntent().getStringExtra("env_json");
        if (envJson == null) envJson = "[]";
        stopSignal = getIntent().getStringExtra("stop_signal");
        if (stopSignal == null) stopSignal = "";

        String tuneName = getIntent().getStringExtra("name");
        ((TextView) findViewById(R.id.tune_title)).setText(
                "守护调参 · " + (tuneName == null ? "" : tuneName));
        cbRestart = findViewById(R.id.cb_restart);
        etMax = findViewById(R.id.et_max);
        etBackoff = findViewById(R.id.et_backoff);
        etStable = findViewById(R.id.et_stable);
        etStopTimeout = findViewById(R.id.et_stop_timeout);
        etStartDelay = findViewById(R.id.et_start_delay);

        cbRestart.setChecked(getIntent().getBooleanExtra("restart", true));
        etMax.setText(String.valueOf(getIntent().getIntExtra("max_restarts", 0)));
        etBackoff.setText(String.valueOf(getIntent().getIntExtra("backoff_max_sec", 0)));
        etStable.setText(String.valueOf(getIntent().getIntExtra("stable_sec", 0)));
        etStopTimeout.setText(String.valueOf(getIntent().getIntExtra("stop_timeout_sec", 0)));
        etStartDelay.setText(String.valueOf(getIntent().getIntExtra("start_delay_sec", 0)));

        btnSave = findViewById(R.id.btn_save);
        btnSave.setOnClickListener(v -> save());
        findViewById(R.id.btn_back).setOnClickListener(v -> finish());
    }

    private void save() {
        if (id == null || id.isEmpty()) { toast("没有要调参的服务"); return; }
        // 上限与 Go validTune 一致，先在表单里拦，别等守护进程拒绝。
        Integer max = parseField(etMax, "最大重启次数", true, 1000);
        Integer backoff = parseField(etBackoff, "退避上限", false, 3600);
        Integer stable = parseField(etStable, "稳定秒数", false, 3600);
        Integer stopTimeout = parseField(etStopTimeout, "停止超时", false, 300);
        Integer startDelay = parseField(etStartDelay, "启动延迟", false, 600);
        if (max == null || backoff == null || stable == null
                || stopTimeout == null || startDelay == null) return;
        try {
            JSONObject t = new JSONObject();
            t.put("restart", cbRestart.isChecked());
            t.put("max_restarts", max.intValue());
            t.put("backoff_max_sec", backoff.intValue());
            t.put("stable_sec", stable.intValue());
            t.put("stop_timeout_sec", stopTimeout.intValue());
            // svc.tune 是整份替换：stop_signal 也原样带回，不然每次保存都会被清成空串（= SIGTERM）
            t.put("stop_signal", stopSignal);
            t.put("start_delay_sec", startDelay.intValue());
            t.put("env", new JSONArray(envJson));
            // J9-P2-6：校验都过了才上锁——解析失败直接 return 时不能锁，
            // 否则按钮永远点不了。锁在每次完成路径里由 resetSave() 解开。
            if (saving) return;
            saving = true;
            if (btnSave != null) btnSave.setEnabled(false);
            final android.content.Context appCtx = getApplicationContext();
            new Thread(() -> {
                try {
                    DaemonClient c = UiHelper.clientFromPrefs(appCtx);
                    String msg = c.cmdData("svc.tune", t, id);
                    UiHelper.runOnUiSafe(this, () -> {
                        resetSave();
                        toast(msg.isEmpty() ? "调参已保存" : msg);
                        finish();
                    });
                } catch (Exception e) {
                    UiHelper.runOnUiSafe(this, () -> {
                        resetSave();
                        toast("保存失败：" + e.getMessage());
                    });
                }
            }).start();
        } catch (Exception e) {
            toast("参数错误：" + e.getMessage());
        }
    }

    /** J9-P2-6：保存流程结束（成功/失败）时解开保存锁、恢复按钮（同 AddServiceActivity.resetSave）。 */
    private void resetSave() {
        saving = false;
        if (btnSave != null) btnSave.setEnabled(true);
    }

    /** 与 MainActivity.saveInterval 一致：解析失败或为负就 toast 并拒绝保存，
     * 不再静默变 0 发给守护进程。 */
    private Integer parseField(EditText et, String label, boolean allowMinusOne, int max) {
        int v;
        try {
            v = Integer.parseInt(et.getText().toString().trim());
        } catch (Exception e) {
            toast(label + "请输入数字");
            return null;
        }
        if (v < 0 && !(allowMinusOne && v == -1)) {
            toast(label + "不能是负数");
            return null;
        }
        if (v > max) {
            toast(label + "不能超过 " + max);
            return null;
        }
        return v;
    }

    private void toast(String s) {
        Toast.makeText(this, s, Toast.LENGTH_SHORT).show();
    }
}
