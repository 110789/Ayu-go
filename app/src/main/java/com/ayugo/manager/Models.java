package com.ayugo.manager;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.ArrayList;
import java.util.List;

/** 从守护进程 status 响应解析出的状态模型（字段名与源码 ipc.go 的 Report 一致）。 */
public class Models {

    public static class Svc {
        public String id = "";
        public String name = "";
        public String kind = "";
        public String dir = "";
        public String exe = "";
        public String args = "";
        public String startCmd = "";
        public String stopCmd = "";
        public int port;
        public String url = "";
        public String match = "";
        public boolean running;
        public long uptime;
        public long memKb;
        public int pid;
        public boolean auto;
        public boolean restart;
        public boolean log;
        public String logDir = ""; // 1.0.118：自定义日志目录（""=默认跟配置走）
        public String logPath = "";
        public String icon = ""; // 1.0.74：服务图标名（""=自动，"none"=无图标，其余是内置图标名或 "letter"）
        public boolean gaveUp;
        public String lastExit = "";
        public int restarts;
        public int maxRestarts;
        public int backoffMaxSec;
        public int stableSec;
        public int stopTimeoutSec;
        public String stopSignal = "";
        public int startDelaySec;
        public java.util.List<String> env = new java.util.ArrayList<>();

        static Svc from(JSONObject o) {
            Svc s = new Svc();
            s.id = o.optString("id", "");
            s.name = o.optString("name", "");
            s.kind = o.optString("kind", "");
            s.dir = o.optString("dir", "");
            s.exe = o.optString("exe", "");
            s.args = o.optString("args", "");
            s.startCmd = o.optString("start_cmd", "");
            s.stopCmd = o.optString("stop_cmd", "");
            s.port = o.optInt("port", 0);
            s.url = o.optString("url", "");
            s.match = o.optString("match", "");
            s.running = o.optBoolean("running", false);
            s.uptime = o.optLong("uptime", 0);
            s.memKb = o.optLong("mem_kb", 0);
            org.json.JSONArray pids = o.optJSONArray("pids");
            if (pids != null && pids.length() > 0) s.pid = pids.optInt(0);
            s.auto = o.optBoolean("auto", false);
            s.restart = o.optBoolean("restart", false);
            s.log = o.optBoolean("log", false);
            s.logDir = o.optString("log_dir", "");
            s.logPath = o.optString("log_path", "");
            s.icon = o.optString("icon", "");
            s.gaveUp = o.optBoolean("gave_up", false);
            s.lastExit = o.optString("last_exit", "");
            s.restarts = o.optInt("restarts", 0);
            s.maxRestarts = o.optInt("max_restarts", 0);
            s.backoffMaxSec = o.optInt("backoff_max_sec", 0);
            s.stableSec = o.optInt("stable_sec", 0);
            s.stopTimeoutSec = o.optInt("stop_timeout_sec", 0);
            s.stopSignal = o.optString("stop_signal", "");
            s.startDelaySec = o.optInt("start_delay_sec", 0);
            JSONArray env = o.optJSONArray("env");
            if (env != null) {
                for (int i = 0; i < env.length(); i++) s.env.add(env.optString(i));
            }
            return s;
        }
    }

    public static class Task {
        public String id = "";
        public String name = "";
        public String trigger = "";
        public String text = "";
        public String cmd = "";
        public String dir = "";
        public int timeoutSec;
        public boolean enabled;
        public String icon = ""; // 1.0.130：任务图标名（""=自动按名字推断首字母，"none"=不显示，Go 的 Task.Icon 同语义）
        public long lastUnix;
        public int lastRc;
        public boolean running;
        public String logPath = "";

        static Task from(JSONObject o) {
            Task t = new Task();
            t.id = o.optString("id", "");
            t.name = o.optString("name", "");
            t.trigger = o.optString("trigger", "");
            t.text = o.optString("text", "");
            t.cmd = o.optString("cmd", "");
            t.dir = o.optString("dir", "");
            t.timeoutSec = o.optInt("timeout_sec", 0);
            t.enabled = o.optBoolean("enabled", false);
            t.icon = o.optString("icon", "");
            t.lastUnix = o.optLong("last_unix", 0);
            t.lastRc = o.optInt("last_rc", 0);
            t.running = o.optBoolean("running", false);
            t.logPath = o.optString("log_path", "");
            return t;
        }
    }

    public static class Report {
        public String root = "";
        public String configPath = "";
        public int checkSec;
        public boolean alarmDead; // J9-P2-9：守护进程告警循环是否已死（60 秒重建失败后仍死）
        public int daemonPid; // 1.0.73：守护进程自身的 PID
        public long daemonMemKb; // 1.0.73：守护进程自身的常驻内存（KB）
        // 1.0.144：日志自动清理设定与上次清理时间（日志弹窗预填用；
        // 老守护进程没有这三个字段时 optBoolean/optInt/optLong 给默认值）。
        public boolean logCleanupEnabled = true;
        public int logCleanupDays = 30;
        public long lastLogCleanupUnix;
        public List<Svc> services = new ArrayList<>();
        public List<String> allServiceIds = new ArrayList<>(); // 1.0.131：全量服务 id（含 hidden 的），按守护进程配置顺序
        public List<Task> tasks = new ArrayList<>();

        static Report from(JSONObject o) {
            Report r = new Report();
            r.root = o.optString("root", "");
            r.configPath = o.optString("config_path", "");
            r.checkSec = o.optInt("check_sec", 0);
            r.alarmDead = o.optBoolean("alarm_dead", false);
            r.daemonPid = o.optInt("daemon_pid", 0);
            r.daemonMemKb = o.optLong("daemon_mem_kb", 0);
            r.logCleanupEnabled = o.optBoolean("log_cleanup_enabled", true);
            r.logCleanupDays = o.optInt("log_cleanup_days", 30);
            r.lastLogCleanupUnix = o.optLong("last_log_cleanup_unix", 0);
            JSONArray svcs = o.optJSONArray("services");
            if (svcs != null) {
                for (int i = 0; i < svcs.length(); i++) {
                    JSONObject s = svcs.optJSONObject(i);
                    if (s == null) continue;
                    // 1.0.131：allServiceIds 记全量顺序（含 hidden 的服务）：
                    // svc.reorder 要求精确全排列，少了 hidden 的会被守护进程拒绝。
                    r.allServiceIds.add(s.optString("id", ""));
                    if (!s.optBoolean("hidden", false)) r.services.add(Svc.from(s));
                }
            }
            JSONArray tasks = o.optJSONArray("tasks");
            if (tasks != null) {
                for (int i = 0; i < tasks.length(); i++) {
                    JSONObject t = tasks.optJSONObject(i);
                    if (t != null) r.tasks.add(Task.from(t));
                }
            }
            return r;
        }
    }

    /** 只在运行中的服务上调（MainActivity 服务卡片 running 分支）：刚启动不足 1 秒时显示“刚启动”。 */
    public static String fmtUptime(long sec) {
        if (sec <= 0) return "刚启动";
        long d = sec / 86400, h = (sec % 86400) / 3600, m = (sec % 3600) / 60;
        if (d > 0) return "已运行 " + d + " 天 " + h + " 小时";
        if (h > 0) return "已运行 " + h + " 小时 " + m + " 分";
        if (m > 0) return "已运行 " + m + " 分钟";
        return "已运行 " + sec + " 秒";
    }

    /** 内存 KB 转成人话：>= 1MB 显示一位小数 MB，否则显示 KB。 */
    public static String fmtMem(long kb) {
        if (kb >= 1024) return String.format(java.util.Locale.US, "%.1f MB", kb / 1024.0);
        return kb + " KB";
    }

    public static String fmtTime(long unix) {
        if (unix <= 0) return "还没运行过";
        java.text.SimpleDateFormat f = new java.text.SimpleDateFormat(
                "yyyy-MM-dd HH:mm", java.util.Locale.getDefault());
        return f.format(new java.util.Date(unix * 1000L));
    }
}
