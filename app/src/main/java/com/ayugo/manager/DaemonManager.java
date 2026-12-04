package com.ayugo.manager;

import android.content.Context;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.TimeUnit;

/**
 * root 与守护进程生命周期。
 * App 自带管理核心，不用填路径：配置与日志固定放在 FIXED_ROOT。
 * 首次启动如果那里还没有配置，会自动把旧目录（正在跑的守护进程 / 记住的
 * 目录 / 1.0.x 存下的目录）的服务和任务搬过来——用守护进程自己的
 * storage.set 搬，配置、日志、运行状态一起搬，旧目录原文件保留；
 * 搬完旧守护进程停掉，新守护进程在固定目录接管。搬家失败也不拦着用，
 * 先继续用旧目录。
 * 之后 App 的每次 IPC 都走 su 桥（见 DaemonClient）。
 */
public class DaemonManager {

    public static final String BIN_NAME = "Ayu-go";
    public static final String VERSION = "2.1.45";
    /** App 设备加密区根目录（DE 存储）：解锁前就能读，卸载时系统
     *  自动删。1.0.153 起默认管理目录与工作二进制都放这里，
     *  /data/local/tmp 里不再有 Ayu-go 自己的东西。开机脚本除外——
     *  它只能放 /data/adb/service.d/。 */
    public static final String DE_BASE = "/data/user_de/0/com.ayugo.manager";
    /** 工作/开机二进制：DE files 目录下（1.0.153 起；旧址
     *  /data/local/tmp/Ayu-go 与 CE 私有目录二进制废弃）。 */
    public static final String DE_BIN = DE_BASE + "/files/" + BIN_NAME;
    /** App 自带的管理目录（配置、日志、运行状态都放这里），用户不用填、不用管。
     *  与 Go 的 defaultRoot 同值。注意：这里写完整字面量（不拼 DE_BASE），
     *  build.sh/build-ci.sh 的默认目录一致性检查靠 grep 抓这个字面量；
     *  DE_BASE 与这里的前缀是同一目录，改一边时另一边也要改。 */
    public static final String FIXED_ROOT = "/data/user_de/0/com.ayugo.manager/Ayu-go-app";
    /** 本次启动搬过来的旧目录（没有搬就是 null）；搬家失败时的说明。 */
    public static volatile String lastMigrationFrom = null;
    public static volatile String lastMigrationNote = "";
    public static volatile JSONObject lastReport = null;
    /** 标记文件：二进制已是带 ipc 桥命令的新版。1.0.0 的旧二进制没有它，升级后会重解。
     * 1.0.99：标记名带版本号——1.0.98 的 J5-P2-9 把标记改成不带版本的
     * "Ayu-go.ipc1"，升级后私有目录里 2.1.21 的旧二进制 + 旧标记还在，
     * extractBinary 只认标记就直接返回旧二进制，verifyBin 再也没机会跑，
     * 新守护进程永远拉不起来（1.0.98 接管回归的根因）。标记带版本后，
     * 升级 = 标记名对不上 = 强制重解 + verifyBin，平时仍免 su。
     * 1.0.109：标记内容是二进制的 SHA256——同版本内二进制坏了但标记
     * 还在时，旧逻辑会直接返回坏二进制；现在先对 SHA，对不上就重解。
     * ≤1.0.108 的标记是空文件，读不到合法 SHA 就当没有标记，升级后
     * 第一次启动重解一次、把标记补成带 SHA 的。 */
    private static final String IPC_MARKER = BIN_NAME + ".ipc1." + VERSION;

    /** App 的 DE files 目录（createDeviceProtectedStorageContext().
     *  getFilesDir()）：工作/开机二进制放这里。DE 区解锁前就能读，
     *  卸载时系统自动删；1.0.153 起不再用 CE 私有目录放二进制。 */
    public static File deFilesDir(Context ctx) {
        return ctx.createDeviceProtectedStorageContext().getFilesDir();
    }

    /** su -c 执行命令，返回 stdout（超时、失败或退出码非 0 返回 null）。 */
    public static String runSu(String cmd, int timeoutSec) {
        return runSuRaw(new String[]{"su", "-c", cmd}, timeoutSec);
    }

    /** 按给定的 su 参数表执行命令（runSu 的底层实现，供 -mm 调用）。 */
    private static String runSuRaw(String[] argv, int timeoutSec) {
        Process p = null;
        try {
            // stderr 合并到 stdout：只读 stdout 时 stderr 写满 64KB 管道会把子进程堵死。
            ProcessBuilder pb = new ProcessBuilder(argv);
            pb.redirectErrorStream(true);
            p = pb.start();
            // 先起读线程泵 stdout 再等退出：输出超 64KB 管道时，先 waitFor
            // 再读会死锁——子进程写满管道退不出，等到超时才被 destroy。
            final Process proc = p;
            final StringBuilder sb = new StringBuilder();
            Thread pump = new Thread(() -> {
                try (BufferedReader br = new BufferedReader(
                        new InputStreamReader(proc.getInputStream()))) {
                    String line;
                    boolean truncated = false;
                    while ((line = br.readLine()) != null) {
                        synchronized (sb) {
                            // J-P2-8：输出无上限会吃光内存，超 1MB 截断并标记。
                            if (sb.length() > 1048576) {
                                if (!truncated) { sb.append("\n…（输出过长，已截断）"); truncated = true; }
                                continue;
                            }
                            if (sb.length() > 0) sb.append("\n");
                            sb.append(line);
                        }
                    }
                } catch (Exception ignored) {
                }
            });
            pump.setDaemon(true);
            pump.start();
            boolean done = p.waitFor(timeoutSec, TimeUnit.SECONDS);
            if (!done) {
                // J5-P2-8：只 destroy()（SIGTERM）杀 su，su 拉起的子命令会变孤儿
                // 继续跑；destroyForcibly() 发 SIGKILL 并等它真退出再返回。
                p.destroyForcibly();
                try { p.waitFor(5, TimeUnit.SECONDS); } catch (Exception ignored) {}
                try { pump.join(2000); } catch (Exception ignored) {}
                return null;
            }
            try { pump.join(5000); } catch (Exception ignored) {}
            synchronized (sb) {
                return p.exitValue() == 0 ? sb.toString() : null;
            }
        } catch (Exception e) {
            return null;
        }
    }

    /** su -c 执行命令，并把 input 写进子进程 stdin（写完即关）。
     * 给 IPC 桥用：请求 JSON 不再拼进命令行——ps 看不到配置内容，
     * 也不受命令行长度限制。Go 侧 runIpcBridge 无参数时即从 stdin 读。 */
    public static String runSuInput(String cmd, String input, int timeoutSec) {
        Process p = null;
        try {
            ProcessBuilder pb = new ProcessBuilder(new String[]{"su", "-c", cmd});
            pb.redirectErrorStream(true);
            p = pb.start();
            final Process proc = p;
            final StringBuilder sb = new StringBuilder();
            Thread pump = new Thread(() -> {
                try (BufferedReader br = new BufferedReader(
                        new InputStreamReader(proc.getInputStream()))) {
                    String line;
                    boolean truncated = false;
                    while ((line = br.readLine()) != null) {
                        synchronized (sb) {
                            // J-P2-8：输出无上限会吃光内存，超 1MB 截断并标记。
                            if (sb.length() > 1048576) {
                                if (!truncated) { sb.append("\n…（输出过长，已截断）"); truncated = true; }
                                continue;
                            }
                            if (sb.length() > 0) sb.append("\n");
                            sb.append(line);
                        }
                    }
                } catch (Exception ignored) {
                }
            });
            pump.setDaemon(true);
            pump.start();
            // 写 stdin 另起线程：请求大于 64KB 时主线程写会堵在管道上，
            // 而桥要先读完 stdin 才回包——写线程和读线程互不堵。
            Thread writer = new Thread(() -> {
                try (OutputStream os = proc.getOutputStream()) {
                    os.write(input.getBytes(StandardCharsets.UTF_8));
                    os.flush();
                } catch (Exception ignored) {
                }
            });
            writer.setDaemon(true);
            writer.start();
            boolean done = p.waitFor(timeoutSec, TimeUnit.SECONDS);
            if (!done) {
                // J5-P2-8：同 runSuRaw，SIGKILL 并等退出；写 stdin 的线程也等一轮，
                // 不然它可能还堵在往已死进程的管道里写。
                p.destroyForcibly();
                try { p.waitFor(5, TimeUnit.SECONDS); } catch (Exception ignored) {}
                try { pump.join(2000); } catch (Exception ignored) {}
                try { writer.join(2000); } catch (Exception ignored) {}
                return null;
            }
            try { pump.join(5000); } catch (Exception ignored) {}
            synchronized (sb) {
                return p.exitValue() == 0 ? sb.toString() : null;
            }
        } catch (Exception e) {
            return null;
        }
    }

    /** su 是否支持 -mm（全局挂载命名空间）。肯定结果一直缓存；
     * 否定结果缓存 10 分钟：首次探测可能因授权弹窗、su 响应慢而超时，
     * 完全不缓存会让每次启动都重测，缓存整个进程生命周期又会让一次
     * 偶然失败把 -mm 修法悄悄禁掉，10 分钟是个折中。 */
    private static volatile Boolean suMmSupported = null;
    private static volatile long suMmNegativeUntil = 0;

    private static boolean suSupportsMm() {
        if (suMmSupported != null && suMmSupported) return true;
        if (System.currentTimeMillis() < suMmNegativeUntil) return false;
        String out = runSuRaw(new String[]{"su", "-mm", "-c", "true"}, 5);
        if (out != null) {
            suMmSupported = true;
            return true;
        }
        suMmNegativeUntil = System.currentTimeMillis() + 10 * 60 * 1000L;
        return false;
    }

    /**
     * 拉起守护进程专用：优先 su -mm（全局挂载命名空间，守护进程及其子进程能
     * 看见 Termux 这类 App 私有目录下的程序，如 /data/data/com.termux/.../node；
     * 普通 su 拉起的守护进程在 App 自己的命名空间里，那个文件根本不存在，
     * 服务会报 127）。不支持 -mm 的 su 回退到普通 su。
     */
    /** probe 非空时：-mm 那次没返回，先 ping 一下守护进程是不是其实已经起来了
     *（nohup & 已经脱离，su 超时不代表没拉起来）。起来了就别再用普通 su 拉
     * 第二个，留一个双进程窗口。 */
    private static String runDaemonSu(String cmd, int timeoutSec, DaemonClient probe) {
        if (suSupportsMm()) {
            String out = runSuRaw(new String[]{"su", "-mm", "-c", cmd}, timeoutSec);
            if (out != null) return out;
            if (probe != null) {
                try { if ("pong".equals(probe.ping())) return ""; } catch (Exception ignored) {}
            }
        }
        return runSu(cmd, timeoutSec);
    }

    public static boolean hasRoot() {
        String out = runSu("id -u", 5);
        return out != null && out.trim().equals("0");
    }

    private static boolean verifyBin(String bin) {
        String out = runSu(shellQuote(bin) + " version", 5);
        return out != null && out.contains("Ayu-go " + VERSION);
    }

    /** J9-P1-2：MainActivity 的 DE 二进制 SHA 门共用——1.0.129 起公开，
     *  同步后记 DE_BIN 的 SHA256，下次只比 SHA 就能检出替换/损坏。 */
    public static String sha256File(File f) {
        try (java.io.FileInputStream in = new java.io.FileInputStream(f)) {
            java.security.MessageDigest md = java.security.MessageDigest.getInstance("SHA-256");
            byte[] buf = new byte[65536];
            int n;
            while ((n = in.read(buf)) > 0) md.update(buf, 0, n);
            StringBuilder sb = new StringBuilder();
            for (byte v : md.digest()) sb.append(String.format("%02x", v));
            return sb.toString();
        } catch (Exception e) {
            return null;
        }
    }

    /** 私有目录里已校验过的二进制路径（只看文件和标记，不调 su 验版本）。
     * 标记文件名带版本号（见 IPC_MARKER），只在解包时 verifyBin 通过后才建，
     * 所以有标记即表示这份拷贝就是当前 VERSION 且曾经验过；版本一升标记名
     * 就对不上，调用方会重解，不会再把旧版二进制当成已校验的返回。
     * 1.0.109：光有标记还不够，标记里还存着解包时二进制的 SHA256，
     * 这里先对 SHA 再信任——同版本内二进制坏了（闪存/别的工具误动）
     * 但标记还在时，旧逻辑会直接返回坏二进制。SHA 是免 su 的本地
     * 计算，快路径不加 su 调用。≤1.0.108 的标记是空文件，读不到合法
     * SHA 就当没有标记，调用方重解一次、把标记补成带 SHA 的。
     * 注意：这里只认 DE files 目录里的这一份；1.0.153 之前 CE 私有目录
     *  里的二进制废弃（extractBinaryLocked 验过新二进制后顺手删掉它）。
     *  1.0.150：临时兜底目录已删，extractBinary 失败就直接返回 null，
     *  不再往 /data/local/tmp 里拷。 */
    private static String binPathIfReady(Context ctx) {
        File dir = deFilesDir(ctx);
        File out = new File(dir, BIN_NAME);
        File marker = new File(dir, IPC_MARKER);
        if (out.exists() && marker.exists() && out.length() > 0 && out.canExecute()) {
            String expected = readMarkerSha(marker);
            if (expected != null && expected.equals(sha256File(out))) {
                return out.getAbsolutePath();
            }
        }
        return null;
    }

    /** 读标记文件里的 SHA256（64 位小写十六进制）：读不到或格式不对
     * 返回 null（≤1.0.108 的空标记走这条路，调用方当没有标记处理）。 */
    private static String readMarkerSha(File marker) {
        try {
            byte[] raw = java.nio.file.Files.readAllBytes(marker.toPath());
            String s = new String(raw, StandardCharsets.UTF_8).trim().toLowerCase(java.util.Locale.ROOT);
            if (s.length() != 64) return null;
            for (int i = 0; i < s.length(); i++) {
                char c = s.charAt(i);
                if (!((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'))) return null;
            }
            return s;
        } catch (Exception e) {
            return null;
        }
    }

    /** 把二进制的 SHA256 写进标记文件；写失败返回 false（调用方删标记，
     * 下次启动重解，不把没校验的二进制当成已校验的返回）。 */
    private static boolean writeMarkerSha(File marker, File bin) {
        String sha = sha256File(bin);
        if (sha == null) return false;
        try (FileOutputStream fos = new FileOutputStream(marker)) {
            fos.write(sha.getBytes(StandardCharsets.UTF_8));
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    /** 解包互斥：两个并发调用共用同一个 Ayu-go.tmp 会写坏二进制。 */
    private static final Object EXTRACT_LOCK = new Object();

    /** 把内嵌二进制解到 App 的 DE files 目录，返回绝对路径（失败返回 null）。 */
    public static String extractBinary(Context ctx) {
        synchronized (EXTRACT_LOCK) {
            return extractBinaryLocked(ctx);
        }
    }

    /** 1.0.153：旧版 CE 私有目录里的二进制与标记在 DE 二进制验过后
     *  顺手删掉（只剩 DE 这一份；删不掉也不影响——卸载时系统会清 CE
     *  目录）。只在新二进制已验证时删：解包失败时旧二进制还在，App
     *  还能用旧守护进程兜底（旧守护进程靠 inode 继续跑，不依赖路径）。 */
    private static void cleanupLegacyCeBinary(Context ctx) {
        try {
            new File(ctx.getFilesDir(), BIN_NAME).delete();
            new File(ctx.getFilesDir(), BIN_NAME + ".ipc1").delete();
            File[] stale = ctx.getFilesDir().listFiles((dir, name) ->
                    name.startsWith(BIN_NAME + ".ipc1."));
            if (stale != null) for (File f : stale) f.delete();
        } catch (Exception ignored) {}
    }

    private static String extractBinaryLocked(Context ctx) {
        try {
            // J5-P2-9：快路径不再每次调 verifyBin（一次 su），改用免 su 的
            // binPathIfReady() 认标记文件；标记只在解包后 verifyBin 通过时才建，
            // 有标记即表示这份拷贝曾经验过。verifyBin 只在无标记/刚解包后做。
            // 1.0.99：标记文件名带版本号（见 IPC_MARKER），1.0.98 不带版本是
            // 接管回归的根因——旧版二进制 + 旧标记会让这里直接返回旧二进制。
            String ready = binPathIfReady(ctx);
            if (ready != null) {
                cleanupLegacyCeBinary(ctx);
                return ready;
            }
            File dir = deFilesDir(ctx);
            dir.mkdirs();
            File out = new File(dir, BIN_NAME);
            File marker = new File(dir, IPC_MARKER);
            // 先写临时文件再原子重命名，失败不留半截二进制；流用 try-with-resources 关掉。
            File tmp = new File(dir, BIN_NAME + ".tmp");
            try (InputStream in = ctx.getAssets().open(BIN_NAME);
                 FileOutputStream fos = new FileOutputStream(tmp)) {
                byte[] buf = new byte[65536];
                int n;
                while ((n = in.read(buf)) > 0) fos.write(buf, 0, n);
            } catch (Exception e) {
                tmp.delete();
                throw e;
            }
            if (!tmp.renameTo(out)) {
                out.delete();
                if (!tmp.renameTo(out)) {
                    tmp.delete();
                    return null;
                }
            }
            Process chmod = Runtime.getRuntime().exec(new String[]{"chmod", "755", out.getAbsolutePath()});
            if (!chmod.waitFor(10, TimeUnit.SECONDS)) { chmod.destroy(); return null; }
            // 校验重试一次（1.0.147）：首次运行时 root 授权弹窗可能还没点，
            // verifyBin 只有 5 秒超时；等 2 秒再验一次，只重试一次。两次都
            // 失败就返回 null，不再兜底——用户点了授权重进 App 就好。
            boolean ok = out.canExecute() && verifyBin(out.getAbsolutePath());
            if (!ok) {
                try {
                    Thread.sleep(2000);
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                }
                ok = out.canExecute() && verifyBin(out.getAbsolutePath());
            }
            if (ok) {
                // 1.0.109：标记里写进二进制的 SHA，下次启动 binPathIfReady
                // 先对 SHA 再信任；写不进去就删标记——这一次照常用，下次
                // 启动重解，不把没校验的二进制当成已校验的返回。
                if (!writeMarkerSha(marker, out)) marker.delete();
                // 1.0.99：清掉 ≤1.0.98 留下的不带版本旧标记，避免它以后被误认。
                new File(dir, BIN_NAME + ".ipc1").delete();
                // D6-J3：清掉旧版本留下的标记（Ayu-go.ipc1.<旧版本>），只留
                // 当前版本这份——每次升级留一个，越攒越多。
                File[] stale = dir.listFiles((d, name) ->
                        name.startsWith(BIN_NAME + ".ipc1.") && !name.equals(IPC_MARKER));
                if (stale != null) for (File f : stale) f.delete();
                cleanupLegacyCeBinary(ctx);
                return out.getAbsolutePath();
            }
            return null;
        } catch (Exception e) {
            return null;
        }
    }

    /** 守护进程进程信息（ps 读到的）。bin 是命令行里的二进制路径，
     * 没有 --dir 的进程（如开机脚本拉起的）靠默认目录里的选择文件
     * 锚点反查目录。 */
    public static class DaemonProc {
        public int pid;
        public int uid;
        public String root = "";
        public String bin = "";
    }

    /** ps 里全部正在跑的 Ayu-go daemon（解析一次，D-J16：三处共用，不再各跑一遍 ps 再各切一遍行）。 */
    private static List<DaemonProc> listDaemonProcs() {
        List<DaemonProc> list = new ArrayList<>();
        String out = runSu("ps -A -o PID,UID,ARGS", 5);
        if (out == null) return list;
        for (String line : out.split("\n")) {
            DaemonProc d = parseDaemonProcLine(line);
            if (d != null) list.add(d);
        }
        return list;
    }

    /** ps 里全部正在跑的 Ayu-go daemon（任意 UID）。两个守护进程同时跑
     *（不同目录）时，按目录挑走 findDaemonProc(root)，别拿第一个。 */
    public static List<DaemonProc> findAllDaemonProcs() {
        return listDaemonProcs();
    }

    /** 按配置目录过滤的 findDaemonProc：两个守护进程同时跑时，只认管这个目录的那个。
     * 没有 --dir 的进程（开机脚本拉起的）用默认目录里的选择文件锚点反查目录，
     * 不然按目录永远查不到它，停旧进程、等退出这些判断都会误判。 */
    public static DaemonProc findDaemonProc(String root) {
        // J5-P2-5：root 为空时不再回退到 ps 里第一个进程——那可能是别的目录的
        // 守护进程，调用方按它停进程会停错。不知道当前目录时调用方先 probeRoot()
        // 确认，确认不了就拒绝操作（见 MainActivity.doSaveDir）。
        if (root == null || root.isEmpty()) return null;
        for (DaemonProc d : listDaemonProcs()) {
            if (sameRoot(d.root, root)) return d;
            if (d.root.isEmpty()) {
                String resolved = resolveDaemonRoot(d);
                if (!resolved.isEmpty() && sameRoot(resolved, root)) {
                    d.root = resolved;
                    return d;
                }
            }
        }
        return null;
    }

    /** 没有 --dir 的守护进程：读默认管理目录里的选择文件锚点反查目录。
     * 选择文件 1.0.152 起搬进 Root/运行状态/（<Root>/运行状态/Ayu-go.last-dir.<uid>.json），
     * 所管 Root 不是默认目录时守护进程另在默认目录里写一份锚点，
     * 所以只读默认目录这一处就能反查到；查不到就返回空串，
     * 调用方按“不知道”处理。包内可见：NotifyReceiver 读 token 时
     * 也要给无 --dir 的守护进程反查目录。 */
    static String resolveDaemonRoot(DaemonProc d) {
        if (d == null) return "";
        String sel = FIXED_ROOT + "/运行状态/Ayu-go.last-dir." + d.uid + ".json";
        String content = runSu("cat " + shellQuote(sel), 5);
        if (content == null) return "";
        try {
            JSONObject o = new JSONObject(content);
            String r = o.optString("root", "");
            if (r.isEmpty()) r = o.optString("Root", "");
            return r;
        } catch (Exception ignored) {
            return "";
        }
    }

    /** 目录是否相同（忽略末尾的斜杠，避免 --dir 传参与解析时的细微差别导致认不出）。 */
    private static boolean sameRoot(String a, String b) {
        if (a == null || b == null) return false;
        return stripSlash(a).equals(stripSlash(b));
    }

    static String stripSlash(String s) { // 包内可见：MainActivity.saveDir 的同目录比较也要用它
        while (s.length() > 1 && s.endsWith("/")) s = s.substring(0, s.length() - 1);
        return s;
    }

    /** 解析 ps 的一行：是 Ayu-go daemon 进程就返回 DaemonProc，否则 null。
     * 行尾必须是 " daemon"：IPC 桥进程（… ipc '<JSON>'）行尾是 JSON，不会被误认，
     * JSON 里即便出现 daemon 一词也不会把它当成守护进程。 */
    private static DaemonProc parseDaemonProcLine(String line) {
        if (line == null) return null;
        String t = line.trim();
        if (!t.contains("Ayu-go") || !t.endsWith(" daemon")) return null;
        String[] f = t.split("\\s+");
        if (f.length < 3) return null;
        try {
            DaemonProc d = new DaemonProc();
            d.pid = Integer.parseInt(f[0]);
            d.uid = Integer.parseInt(f[1]);
            d.bin = f[2];
            // J-P2-12：--dir 从二进制路径之后找起，目录/二进制路径本身含 "--dir " 时不再错位。
            int binEnd = t.indexOf(d.bin) >= 0 ? t.indexOf(d.bin) + d.bin.length() : 0;
            int di = t.indexOf("--dir ", binEnd);
            if (di < 0) di = t.indexOf("--dir ");
            if (di >= 0) {
                String rest = t.substring(di + 6).trim();
                // A7-P2-19：用最后一个 " daemon" 切一次（与 --dir= 分支同款写法），
                // 目录名本身以 " daemon" 结尾时不再被多剥。
                int sp = rest.lastIndexOf(" daemon");
                if (sp >= 0) rest = rest.substring(0, sp).trim();
                d.root = rest;
            } else {
                int eq = t.indexOf("--dir=", binEnd);
                if (eq < 0) eq = t.indexOf("--dir=");
                if (eq >= 0) {
                    String rest = t.substring(eq + 6).trim();
                    int sp = rest.lastIndexOf(" daemon");
                    if (sp >= 0) rest = rest.substring(0, sp).trim();
                    d.root = rest;
                }
            }
            return d;
        } catch (Exception ignored) {
            return null;
        }
    }

    /** PID 是否还活着：返回 null 表示 su 没返回（未知，按活着处理，别误判已死，J-P2-14）。
     * 命令本身恒退出 0（echo ALIVE/DEAD），su 失败才返回 null，这样“真死了”和“su 没返回”能分开。 */
    private static Boolean pidAlive(int pid) {
        String out = runSu("kill -0 " + pid + " 2>/dev/null && echo ALIVE || echo DEAD", 2);
        if (out == null) return null;
        return "ALIVE".equals(out.trim());
    }

    /** 等指定 PID 退出（最长 timeoutMs），su 失败时按未死处理继续等。D-J17：两段等待循环共用它。
     * J5-P2-4：包内可见，MainActivity.doSaveDir 切目录时也用它等旧守护进程退出。 */
    static boolean waitPidGone(int pid, long timeoutMs) {
        long deadline = System.currentTimeMillis() + timeoutMs;
        while (System.currentTimeMillis() < deadline) {
            if (Boolean.FALSE.equals(pidAlive(pid))) return true;
            try { Thread.sleep(100); } catch (InterruptedException ignored) { return false; }
        }
        return Boolean.FALSE.equals(pidAlive(pid));
    }

    /** 等指定守护进程真的退出（quit 后用）。返回 true 表示已退出，false 表示超时。
     * 用 kill -0 按 PID 探存在性，不依赖 ps 行解析；拿不到 PID 时退回按目录查。 */
    private static boolean waitDaemonGone(DaemonProc old, String root, long timeoutMs) {
        long deadline = System.currentTimeMillis() + timeoutMs;
        while (System.currentTimeMillis() < deadline) {
            boolean gone;
            if (old != null && old.pid > 0) {
                gone = Boolean.FALSE.equals(pidAlive(old.pid));
            } else {
                gone = findDaemonProc(root) == null;
            }
            if (gone) return true;
            try { Thread.sleep(200); } catch (InterruptedException ignored) { return false; }
        }
        return false;
    }

    /** 停一个守护进程：先 SIGTERM 等一轮（Go 守护进程收到 SIGTERM 会优雅退出），
     * 还在就补一次 SIGKILL 再等一轮，仍在才返回 false。调用方三处都要走它，
     * 别只发一次 SIGTERM 就当停了。 */
    public static boolean killDaemonAndWait(DaemonProc proc, String root) {
        if (proc == null) return true;
        // J-P1-9：按 PID 判死，不用“按目录查不到”判死——无 --dir 的守护进程
        // 与 ps 为空时按目录永远查不到，会把活着的进程误判成已死。
        runSu("kill " + proc.pid, 5);
        if (waitPidGone(proc.pid, 3000)) return true;
        runSu("kill -9 " + proc.pid, 5);
        return waitPidGone(proc.pid, 3000);
    }

    /** 从记住的目录文件找配置目录：<Root>/运行状态/Ayu-go.last-dir.<uid>.json 里有 Root。 */
    public static String findRememberedRoot() {
        // 1) 默认管理目录里的选择文件锚点（1.0.152：选择文件搬进 Root/运行状态/，
        // 所管 Root 不是默认目录时守护进程另在默认目录写一份锚点）。
        StringBuilder probes = new StringBuilder();
        probes.append("ls ").append(FIXED_ROOT).append("/运行状态/Ayu-go.last-dir.*.json 2>/dev/null; ");
        // 2) 全盘找记录文件（记录文件 1.0.152 起在 Root/运行状态/ 里，不在二进制旁；
        // 自定义 Root 可能在 /data 下，另加一层浅找）。
        probes.append("find /data/local/tmp /data/data/com.termux/files/home /sdcard /storage/emulated/0 ")
                .append("-maxdepth 4 -name '*.last-dir.*.json' 2>/dev/null; ");
        probes.append("find /data -maxdepth 2 -name '*.last-dir.*.json' 2>/dev/null; ");
        String out = runSu(probes.toString(), 10);
        if (out != null) {
            for (String path : out.split("\n")) {
                path = path.trim();
                if (path.isEmpty()) continue;
                String content = runSu("cat " + shellQuote(path), 5);
                if (content == null) continue;
                try {
                    JSONObject o = new JSONObject(content);
                    String root = o.optString("root", "");
                    if (root.isEmpty()) root = o.optString("Root", "");
                    if (!root.isEmpty()) return root;
                } catch (Exception ignored) {}
            }
        }
        // 3) 兜底：找 ayu.json，配置在 <目录>/配置/ayu.json
        String found = runSu("find /data/local/tmp /data/data/com.termux/files/home "
                + "-maxdepth 4 -name ayu.json 2>/dev/null", 10);
        if (found != null) {
            for (String path : found.split("\n")) {
                path = path.trim();
                if (path.isEmpty()) continue;
                File cfg = new File(path);
                File parent = cfg.getParentFile();
                if (parent != null) {
                    // J-P1-7：分层布局 <root>/配置/ayu.json 才上溯一级；
                    // 平铺 <root>/ayu.json 时父目录本身就是 root，别再往上算一级。
                    File root = "配置".equals(parent.getName()) ? parent.getParentFile() : parent;
                    if (root != null && root.isAbsolute()) return root.getAbsolutePath();
                }
            }
        }
        return null;
    }

    /** 读日志文件后 N 行（root 读，任何属主的日志都能看）。 */
    public static String tailLog(String path, int lines) {
        if (path == null || path.isEmpty()) return "没有日志文件";
        String out = runSu("tail -n " + lines + " " + shellQuote(path), 10);
        if (out == null) return "读日志失败（路径：" + path + "）";
        return out.isEmpty() ? "（日志还是空的）" : out;
    }

    public static String shellQuote(String s) {
        return "'" + s.replace("'", "'\\''") + "'";
    }

    /** 设置页「自动探测」用：正在跑的守护进程 → 记住的目录 → 1.0.x 存下的目录。 */
    public static String probeRoot(Context ctx) {
        return detectOldRoot(ctx);
    }

    /** 探测旧配置目录：正在跑的守护进程 → 记住的目录 → 1.0.x 存下的目录。
     * 多个守护进程同时跑时不只认 ps 里第一个：先看有没有哪个的目录与
     * 记住的目录/偏好目录一致，有就优先认它；没有才认第一个带目录的。 */
    private static String detectOldRoot(Context ctx) {
        String remembered = findRememberedRoot();
        String saved = ctx.getSharedPreferences("ayu_native", Context.MODE_PRIVATE)
                .getString("root_dir", "");
        List<DaemonProc> procs = findAllDaemonProcs();
        for (DaemonProc proc : procs) {
            if (proc.root.isEmpty()) {
                String resolved = resolveDaemonRoot(proc);
                if (!resolved.isEmpty()) proc.root = resolved;
            }
            if (!proc.root.isEmpty()
                    && (sameRoot(proc.root, remembered) || sameRoot(proc.root, saved))) {
                return proc.root;
            }
        }
        for (DaemonProc proc : procs) {
            if (!proc.root.isEmpty()) return proc.root;
        }
        if (remembered != null && !remembered.isEmpty()) return remembered;
        return saved.isEmpty() ? null : saved;
    }

    private static boolean configExists(String root) {
        return runSu("test -f " + shellQuote(root + "/配置/ayu.json")
                + " -o -f " + shellQuote(root + "/ayu.json") + " && echo yes", 5) != null;
    }

    /**
     * 把旧目录的配置搬到 FIXED_ROOT。步骤：旧目录必须真有配置；先停掉非 root 的
     * 旧守护进程，改由 root 守护进程读同一份配置；用它自己的 storage.set 搬家
     * （配置、日志、运行状态一起搬，旧文件原样保留）；再停掉旧守护进程，确认它
     * 真的走了才返回——否则新旧两个守护进程会同时管同一批服务。
     */
    private static void migrateOldToFixed(String bin, String oldRoot) throws Exception {
        if (!configExists(oldRoot)) {
            throw new Exception("旧目录里没有找到配置（" + oldRoot + "）");
        }
        DaemonProc proc = findDaemonProc(oldRoot);
        if (proc != null && proc.uid != 0) {
            // 非 root 的旧守护进程先停掉；停不掉也不在这里拦，后面 ping 旧守护进程
            // 还能连上就继续搬家，最后那道检查会再拦一次。
            killDaemonAndWait(proc, oldRoot);
        }
        DaemonClient oldClient = new DaemonClient(bin, oldRoot);
        String lastErr = "";
        boolean up = false;
        try {
            up = "pong".equals(oldClient.ping());
        } catch (Exception e) {
            lastErr = e.getMessage();
        }
        if (!up) {
            String cmd = "nohup " + shellQuote(bin) + " --dir " + shellQuote(oldRoot)
                    + " daemon >/dev/null 2>&1 &";
            if (runDaemonSu(cmd, 5, oldClient) == null) throw new Exception("拉不起旧目录的守护进程：" + lastErr);
            long deadline = System.currentTimeMillis() + 15000;
            while (System.currentTimeMillis() < deadline) {
                try {
                    if ("pong".equals(oldClient.ping())) {
                        up = true;
                        break;
                    }
                } catch (Exception e) {
                    lastErr = e.getMessage();
                }
                Thread.sleep(200);
            }
            if (!up) throw new Exception("旧目录的守护进程起不来：" + lastErr);
        }
        try {
            oldClient.cmd("storage.set", FIXED_ROOT);
        } catch (Exception e) {
            throw new Exception("搬家失败：" + e.getMessage());
        }
        if (!configExists(FIXED_ROOT)) {
            throw new Exception("搬家后新目录里没有配置，旧目录原样保留");
        }
        try {
            oldClient.cmd("quit");
            Thread.sleep(500);
        } catch (Exception ignored) {
        }
        DaemonProc leftover = findDaemonProc(oldRoot);
        if (leftover != null && !killDaemonAndWait(leftover, oldRoot)) {
            throw new Exception("旧守护进程停不掉，怕两个守护进程同时管服务，这次先不动");
        }
    }

    /**
     * 确保 root 守护进程在跑。返回可用的 DaemonClient，失败抛异常说明原因。
     * explicitRoot 为空时用存下的目录（没有就用 FIXED_ROOT）；那里没有配置时
     * 先自动搬家，搬不动就继续用旧目录。传了 explicitRoot 就直接用它（设置页
     * 手动切换走这条路，不搬家，只换目录）。
     */
    public static DaemonClient ensureDaemon(Context ctx) throws Exception {
        return ensureDaemon(ctx, null);
    }

    /** ensureDaemon 互斥：系统深浅切换重建 Activity 时两个实例可能并发 bootstrap，
     * 实例字段 bootstrapping 拦不住另一个实例，并发 ensureDaemon 会同时拉起两个
     * 守护进程。这里用静态锁串行化，第二个进来时第一个已经把守护进程拉起来了，
     * 快路径直接复用。 */
    private static final Object ENSURE_LOCK = new Object();

    public static DaemonClient ensureDaemon(Context ctx, String explicitRoot) throws Exception {
        synchronized (ENSURE_LOCK) {
            return ensureDaemonLocked(ctx, explicitRoot);
        }
    }

    private static DaemonClient ensureDaemonLocked(Context ctx, String explicitRoot) throws Exception {
        lastMigrationFrom = null;
        lastMigrationNote = "";
        lastReport = null;

        boolean hasExplicit = explicitRoot != null && !explicitRoot.isEmpty();
        String rootDir;
        if (hasExplicit) {
            rootDir = explicitRoot;
        } else {
            String saved = ctx.getSharedPreferences("ayu_native", Context.MODE_PRIVATE)
                    .getString("root_dir", "");
            rootDir = saved.isEmpty() ? FIXED_ROOT : saved;
        }

        // 快路径：私有目录里已有校验过的二进制（标记文件在），直接拿 status 当探针。
        // 一次 su 同时验了 root、守护进程存活和版本，省掉 hasRoot、verifyBin、
        // findDaemonProc、ping、version 五次 su。探针失败（没起来、版本不对、
        // 二进制坏了）就落到下面的慢路径，慢路径会重解二进制、走旧流程。
        String readyBin = binPathIfReady(ctx);
        if (readyBin != null) {
            DaemonClient fast = new DaemonClient(readyBin, rootDir);
            try {
                JSONObject rep = fast.report();
                if (VERSION.equals(rep.optString("daemon_version", ""))) {
                    lastReport = rep;
                    return fast;
                }
            } catch (Exception ignored) {
                // 落到慢路径。
            }
        }

        // 慢路径：原来的流程。
        String bin = extractBinary(ctx);
        if (bin == null) throw new Exception("内嵌的 Ayu-go 解不出来或在手机上跑不起来，请重装 App");
        if (!hasExplicit && rootDir.equals(FIXED_ROOT) && !configExists(FIXED_ROOT)) {
            String oldRoot = detectOldRoot(ctx);
            if (oldRoot != null && !oldRoot.isEmpty() && !oldRoot.equals(FIXED_ROOT)) {
                try {
                    migrateOldToFixed(bin, oldRoot);
                    lastMigrationFrom = oldRoot;
                } catch (Exception e) {
                    // 搬家失败不拦着用。但若配置已经搬到新目录（storage.set 成功后才出的错），
                    // 就用新目录，别回退到旧目录——旧目录里已经没有配置了，回退会读到空配置。
                    if (configExists(FIXED_ROOT)) {
                        // J-P1-8：配置已搬过去但旧守护进程可能还没停，先兜底确认它死了再继续，
                        // 否则新旧两个守护进程会同时管同一份配置；停不掉就直接抛异常停下，不拉新。
                        DaemonProc leftover = findDaemonProc(oldRoot);
                        if (leftover != null && !killDaemonAndWait(leftover, oldRoot)) {
                            throw new Exception("旧守护进程停不掉，怕两个守护进程同时管服务，这次先不动："
                                    + e.getMessage());
                        }
                        rootDir = FIXED_ROOT;
                        lastMigrationFrom = oldRoot;
                        lastMigrationNote = "搬家后半段出了点问题，但配置已在新目录，直接用新目录："
                                + e.getMessage();
                    } else {
                        rootDir = oldRoot;
                        lastMigrationNote = "自动搬家失败，先继续用旧目录：" + e.getMessage();
                    }
                }
            }
        }

        DaemonProc old = findDaemonProc(rootDir);
        // 已有非 root 守护进程在跑：直接 kill（SIGTERM 下 Go 守护进程会优雅退出、
        // 保存状态，服务本身继续运行），再由 root 接管。不要用 App 直连发 quit，
        // App 的 UID 和它不一样，连不上（同上）。
        if (old != null && old.uid != 0) {
            if (!killDaemonAndWait(old, rootDir)) {
                throw new Exception("旧守护进程（PID " + old.pid + "）停不掉，请先在 Termux 里停掉它再重试");
            }
        }

        DaemonClient client = new DaemonClient(bin, rootDir);
        String lastErr = "";
        boolean pong = false;
        try { pong = "pong".equals(client.ping()); } catch (Exception e) { lastErr = e.getMessage(); }
        if (pong) {
            boolean versionOk = false;
            try { versionOk = VERSION.equals(client.version()); } catch (Exception e) { lastErr = e.getMessage(); }
            if (versionOk) return client;
            // 版本不对：先让旧守护进程退出，等它真的走了再拉新的。不等它死透就拉新，
            // 新进程会因 socket 被占起不来，随后 ping 到的还是旧的，App 会悄悄复用旧守护进程。
            DaemonProc oldProc = findDaemonProc(rootDir);
            try { client.cmd("quit"); } catch (Exception ignored) {}
            if (!waitDaemonGone(oldProc, rootDir, 5000)) {
                throw new Exception("旧守护进程停不掉（PID "
                        + (oldProc == null ? "未知" : String.valueOf(oldProc.pid))
                        + "），新守护进程起不来。请先在 Termux 里停掉它再重试。");
            }
        }

        if (!pong) {
            // A6-P2-3：ping 不通时先看是不是已有 root 守护进程占着 socket：
            // IPC 挂死的旧进程不杀掉，新守护进程 bind 不上、永远起不来，
            // 15 秒轮询里 ping 到的始终是旧的。杀不掉就直接抛错，文案写
            // kill <pid>——kill 不走 IPC；./Ayu-go quit 走 IPC，挂死的
            // 守护进程根本不会响应，别把用户引向一条走不通的路。
            // （非 root 的旧进程上面已经杀过，这里只剩 root 的。）
            DaemonProc stuck = findDaemonProc(rootDir);
            if (stuck != null && stuck.uid == 0) {
                if (!killDaemonAndWait(stuck, rootDir)) {
                    throw new Exception("守护进程已经在跑（PID " + stuck.pid
                            + "），但 App 连不上它，也停不掉它。请先在 Termux 里执行 kill "
                            + stuck.pid + " 掉它（kill 不走 IPC），再重试。");
                }
            }
        }

        String cmd = "nohup " + shellQuote(bin) + " --dir " + shellQuote(rootDir)
                + " daemon >/dev/null 2>&1 &";
        if (runDaemonSu(cmd, 5, client) == null) throw new Exception("su 拉起守护进程失败，请确认已给 App root 权限");
        long deadline = System.currentTimeMillis() + 15000;
        String runningVersion = "";
        while (System.currentTimeMillis() < deadline) {
            // J-P2-17：轮询用带剩余时间的短超时 ping，别让最后一轮 15 秒的 ping 把 15 秒轮询拖到 30 秒。
            int remainSec = (int) ((deadline - System.currentTimeMillis()) / 1000);
            if (remainSec <= 0) break;
            int probeSec = Math.max(1, Math.min(5, remainSec));
            try {
                if ("pong".equals(client.pingTimeout(probeSec))) {
                    runningVersion = client.versionTimeout(probeSec);
                    if (VERSION.equals(runningVersion)) return client;
                    // ping 通但版本还是旧的：新守护进程没接管，记下实际版本继续等
                    lastErr = "仍是旧版本 " + runningVersion;
                }
            } catch (Exception e) {
                lastErr = e.getMessage();
            }
            Thread.sleep(200);
        }
        DaemonProc proc = findDaemonProc(rootDir);
        if (proc != null) {
            if (!runningVersion.isEmpty()) {
                throw new Exception("守护进程仍是旧版本 " + runningVersion + "（PID " + proc.pid
                        + "），新守护进程没接管。请先在 Termux 里对它执行 ./Ayu-go quit，再重试。");
            }
            throw new Exception("守护进程已经在跑（PID " + proc.pid + "），但 App 连不上它。最后一次错误："
                    + shortConnErr(lastErr) + "。请先在 Termux 里执行 kill " + proc.pid + " 掉它（kill 不走 IPC，./Ayu-go quit 走 IPC、连不上的守护进程不会响应），再重试。");
        }
        throw new Exception("15 秒还没起来（最后一次：" + shortConnErr(lastErr)
                + "）。管理目录：" + rootDir + stillUsingSuffix(ctx, rootDir));
    }

    /** 1.0.147：连接失败的原始报错缩成屏上能看的一句。Go 桥的 dial 报错里
     *  的 socket 哈希由管理目录派生——屏上已直接显示目录，哈希是噪音；
     *  “桥没有返回 JSON”这层包装对用户也是噪音。只留失败种类（连接被拒/
     *  超时……），完整原文进 logcat，定位问题时在日志里还能查到。
     *  已经是中文短句的报错（su 被拒等）原样保留。 */
    static String shortConnErr(String e) {
        if (e == null || e.isEmpty()) return "没有返回";
        android.util.Log.w("Ayu-go", "连接守护进程失败（完整错误）: " + e);
        String s = e;
        if (s.startsWith("桥没有返回 JSON（输出：") && s.endsWith("）")) {
            s = s.substring("桥没有返回 JSON（输出：".length(), s.length() - 1);
        }
        int dial = s.indexOf("dial unix @");
        if (dial >= 0) {
            int colon = s.indexOf(':', dial);
            if (colon >= 0 && colon + 1 < s.length()) s = s.substring(colon + 1).trim();
        }
        if (s.contains("connection refused")) return "连接被拒";
        if (s.contains("connection timed out") || s.contains("timeout")) return "连接超时";
        if (s.contains("no such file or directory")) return "没在监听";
        if (s.length() > 80) return s.substring(0, 80) + "…";
        return s;
    }

    /** 1.0.147：切目录失败时在报错里补一句仍在用的旧目录——设置页显示的
     *  是上次成功的目录（root_dir 偏好，只在 bootstrap 成功时更新），报错
     *  里的是这次尝试的新目录，两处不加标注看起来各说各话。没切目录时
     *  （尝试的目录就是偏好里的）不补。 */
    private static String stillUsingSuffix(Context ctx, String attemptedRoot) {
        try {
            String saved = ctx.getSharedPreferences("ayu_native", Context.MODE_PRIVATE)
                    .getString("root_dir", "");
            if (!saved.isEmpty() && !stripSlash(saved).equals(stripSlash(attemptedRoot))) {
                return "（仍用 " + saved + "）";
            }
        } catch (Exception ignored) {}
        return "";
    }
}
