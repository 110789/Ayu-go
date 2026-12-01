package com.ayugo.manager;

import org.json.JSONArray;
import org.json.JSONObject;

/**
 * Ayu-go 守护进程 IPC 客户端 —— 走 su 桥，不直连套接字。
 *
 * 为什么不能直连：守护进程只接受同 UID 的连接（源码 proc_linux.go 的
 * peerAllowed：cred.Uid == 守护进程 euid）。守护进程是 root 跑的（euid 0），
 * App 是普通应用 UID，直连会被回一句
 * {"ok":false,"msg":"拒绝访问：只允许守护进程所属用户连接"}。
 * 1.0.0 就是这么死的：root 明明给了，ping 永远不通，10 秒后报起不来。
 *
 * 桥的做法：App 用 su 以 root 身份跑内嵌二进制的隐藏命令
 *   Ayu-go --dir <配置目录> ipc
 * 请求 JSON 不拼进命令行、改走 stdin 写进去（DaemonManager.runSuInput），
 * 由它（root 身份）代发一次 IPC，再把守护进程的响应原样印回 stdout。
 * 桥命令在内嵌二进制里（src-pure 的 ipc.go runIpcBridge），失败也以
 * {"ok":false,"msg":...} 的形式回，App 能看到真实原因。
 * 协议本身不变：请求 {"cmd","args","data"}，响应 {"ok","msg","data"}。
 */
public class DaemonClient {

    private final String bin;  // 内嵌二进制绝对路径
    private final String root; // 配置与日志共同目录

    public DaemonClient(String bin, String root) {
        this.bin = bin;
        this.root = root;
    }

    public JSONObject call(JSONObject req) throws Exception {
        return call(req, 15);
    }

    public JSONObject call(JSONObject req, int timeoutSec) throws Exception {
        if (bin == null || bin.isEmpty()) throw new Exception("内嵌的 Ayu-go 二进制不可用");
        if (root == null || root.isEmpty()) throw new Exception("配置目录还没定");
        String cmd = DaemonManager.shellQuote(bin) + " --dir " + DaemonManager.shellQuote(root)
                + " ipc";
        String out = DaemonManager.runSuInput(cmd, req.toString(), timeoutSec);
        if (out == null) throw new Exception("su 执行失败（root 权限被拒或 su 没响应）");
        // 1.0.70：别按行切、只认首个以 { 开头的行——桥若输出多行美化 JSON 或 su 在前
        // 打印了警告行，整段拼起来、取第一个 { 到最后一个 } 再解析（B11）。
        int start = out.indexOf('{');
        int end = out.lastIndexOf('}');
        if (start >= 0 && end > start) {
            try {
                return new JSONObject(out.substring(start, end + 1));
            } catch (Exception e) {
                // J-P2-6：切出来的不是合法 JSON 时也走友好分支，别抛原始 JSONException。
                throw new Exception("桥没有返回 JSON（输出：" + truncate(out.trim()) + "）");
            }
        }
        throw new Exception("桥没有返回 JSON（输出：" + truncate(out.trim()) + "）");
    }

    /** toast 里只放前 200 字，避免整段输出塞进去。 */
    private static String truncate(String s) {
        if (s == null) return "";
        return s.length() > 200 ? s.substring(0, 200) + "…" : s;
    }

    private JSONObject request(String cmd, JSONArray args, JSONObject data) throws Exception {
        return request(cmd, args, data, 15);
    }

    private JSONObject request(String cmd, JSONArray args, JSONObject data, int timeoutSec) throws Exception {
        JSONObject req = new JSONObject();
        req.put("cmd", cmd);
        if (args != null) req.put("args", args);
        if (data != null) req.put("data", data);
        return call(req, timeoutSec);
    }

    /** 返回 msg；ok=false 时抛异常（msg 即原因）。 */
    public String cmd(String cmd, String... args) throws Exception {
        JSONArray a = new JSONArray();
        for (String s : args) a.put(s);
        JSONObject resp = request(cmd, a, null);
        if (!resp.optBoolean("ok", false)) {
            throw new Exception(resp.optString("msg", "操作失败"));
        }
        return resp.optString("msg", "");
    }

    public String cmdData(String cmd, JSONObject data, String... args) throws Exception {
        JSONArray a = new JSONArray();
        for (String s : args) a.put(s);
        JSONObject resp = request(cmd, a, data);
        if (!resp.optBoolean("ok", false)) {
            throw new Exception(resp.optString("msg", "操作失败"));
        }
        return resp.optString("msg", "");
    }

    public String ping() throws Exception {
        return cmd("ping");
    }

    /** J-P2-17：带超时的 ping，供 ensureDaemon 的轮询用（别让一轮 ping 拖过剩余时间）。 */
    public String pingTimeout(int timeoutSec) throws Exception {
        JSONObject resp = request("ping", new JSONArray(), null, timeoutSec);
        if (!resp.optBoolean("ok", false)) {
            throw new Exception(resp.optString("msg", "操作失败"));
        }
        return resp.optString("msg", "");
    }

    public String version() throws Exception {
        return cmd("daemon.version");
    }

    /** J-P2-17：带超时的 version，与 pingTimeout 同款用法。 */
    public String versionTimeout(int timeoutSec) throws Exception {
        JSONObject resp = request("daemon.version", new JSONArray(), null, timeoutSec);
        if (!resp.optBoolean("ok", false)) {
            throw new Exception(resp.optString("msg", "操作失败"));
        }
        return resp.optString("msg", "");
    }

    /** status 命令，返回 Report 整体 JSON。 */
    public JSONObject report() throws Exception {
        JSONObject resp = request("status", null, null);
        if (!resp.optBoolean("ok", false)) {
            throw new Exception(resp.optString("msg", "读取状态失败"));
        }
        JSONObject data = resp.optJSONObject("data");
        if (data == null) throw new Exception("状态缺少 data");
        return data;
    }
}
