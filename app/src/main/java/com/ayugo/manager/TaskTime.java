package com.ayugo.manager;

/** 任务下一次触发时刻与日期标签（1.0.218 从 MainActivity 原样抽出，逻辑未改）。 */
final class TaskTime {
    private TaskTime() {}

    /** 剩余时间标签，精确到分钟（1.0.222）：不足 1 分钟显示“即将”，
     *  不足 1 小时显示“X 分后”，其余“X 小时 Y 分后”，超过一天带天数。
     *  分钟向下取整（已完整剩下的分钟数），不再向上取整成约 X 小时。
     *  打开/刷新主页时算一次，不加轮询。 */
    static String remainLabel(long nowMillis, long nextMillis) {
        long diff = nextMillis - nowMillis;
        if (diff < 60000L) return "即将";
        long totalMin = diff / 60000L;
        long days = totalMin / 1440;
        long hours = (totalMin % 1440) / 60;
        long mins = totalMin % 60;
        StringBuilder b = new StringBuilder();
        if (days > 0) b.append(days).append(" 天 ");
        if (hours > 0) b.append(hours).append(" 小时 ");
        b.append(mins).append(" 分后");
        return b.toString();
    }

    /** 任务下一次触发时刻（毫秒）；无时刻表（事件/开机后）或格式认不出返回 -1。
     *  语义对齐守护进程 spec.Next：week 的星期 1=周一…7=周日；month 当月
     *  没有这一天时兜底到月末；every 以上次运行为基线加间隔，已到期按现在算，
     *  从未跑过（拿不到创建时间）以现在为基线估算。 */
    static long nextTaskMillis(Models.Task task, java.util.Calendar now) {
        String trig = task.trigger.trim();
        java.util.regex.Matcher m;
        m = java.util.regex.Pattern.compile("^daily@(\\d{1,2}):(\\d{2})$").matcher(trig);
        if (m.matches()) {
            int[] hm = parseHm(m.group(1), m.group(2));
            if (hm == null) return -1;
            for (int i = 0; i <= 1; i++) {
                java.util.Calendar c = dayAt(now, i, hm);
                if (c.getTimeInMillis() > now.getTimeInMillis()) return c.getTimeInMillis();
            }
            return -1;
        }
        m = java.util.regex.Pattern
                .compile("^week@([1-7](?:,[1-7])*)@(\\d{1,2}):(\\d{2})$").matcher(trig);
        if (m.matches()) {
            int[] hm = parseHm(m.group(2), m.group(3));
            if (hm == null) return -1;
            java.util.HashSet<Integer> days = new java.util.HashSet<>();
            for (String d : m.group(1).split(",")) days.add(Integer.parseInt(d));
            for (int i = 0; i <= 7; i++) {
                java.util.Calendar c = dayAt(now, i, hm);
                // Calendar:周日=1…周六=7;触发串:1=周一…7=周日。
                int iso = (c.get(java.util.Calendar.DAY_OF_WEEK) + 5) % 7 + 1;
                if (days.contains(iso) && c.getTimeInMillis() > now.getTimeInMillis()) {
                    return c.getTimeInMillis();
                }
            }
            return -1;
        }
        m = java.util.regex.Pattern
                .compile("^month@(\\d{1,2})@(\\d{1,2}):(\\d{2})$").matcher(trig);
        if (m.matches()) {
            int day = Integer.parseInt(m.group(1));
            int[] hm = parseHm(m.group(2), m.group(3));
            if (day < 1 || day > 31 || hm == null) return -1;
            for (int i = 0; i <= 13; i++) {
                java.util.Calendar c = (java.util.Calendar) now.clone();
                c.set(java.util.Calendar.DAY_OF_MONTH, 1);
                c.add(java.util.Calendar.MONTH, i);
                int last = c.getActualMaximum(java.util.Calendar.DAY_OF_MONTH);
                c.set(java.util.Calendar.DAY_OF_MONTH, Math.min(day, last));
                c.set(java.util.Calendar.HOUR_OF_DAY, hm[0]);
                c.set(java.util.Calendar.MINUTE, hm[1]);
                c.set(java.util.Calendar.SECOND, 0);
                c.set(java.util.Calendar.MILLISECOND, 0);
                if (c.getTimeInMillis() > now.getTimeInMillis()) return c.getTimeInMillis();
            }
            return -1;
        }
        m = java.util.regex.Pattern.compile("^every@(\\d+)([smhd])$").matcher(trig);
        if (m.matches()) {
            long n;
            try { n = Long.parseLong(m.group(1)); } catch (Exception e) { return -1; }
            long mult = "s".equals(m.group(2)) ? 1
                    : "m".equals(m.group(2)) ? 60
                    : "h".equals(m.group(2)) ? 3600 : 86400;
            if (n <= 0 || n > (30L * 86400) / mult) return -1;
            long intervalMs = n * mult * 1000L;
            if (intervalMs < 60000L) return -1; // 与守护进程一致:间隔至少 1 分钟
            long base = task.lastUnix > 0 ? task.lastUnix * 1000L : now.getTimeInMillis();
            if (base > now.getTimeInMillis()) base = now.getTimeInMillis(); // 时钟拨回过
            long next = base + intervalMs;
            // 已到期（守护进程马上就会跑）按现在算，排在最前面。
            return Math.max(next, now.getTimeInMillis());
        }
        return -1;
    }

    /** "HH"/"MM" 两段解析成 {时,分}，越界返回 null。 */
    static int[] parseHm(String h, String min) {
        int hh = Integer.parseInt(h), mm = Integer.parseInt(min);
        if (hh > 23 || mm > 59) return null;
        return new int[]{hh, mm};
    }

    /** now 往后 addDays 天的 hm 时刻。 */
    static java.util.Calendar dayAt(java.util.Calendar now, int addDays, int[] hm) {
        java.util.Calendar c = (java.util.Calendar) now.clone();
        c.add(java.util.Calendar.DAY_OF_YEAR, addDays);
        c.set(java.util.Calendar.HOUR_OF_DAY, hm[0]);
        c.set(java.util.Calendar.MINUTE, hm[1]);
        c.set(java.util.Calendar.SECOND, 0);
        c.set(java.util.Calendar.MILLISECOND, 0);
        return c;
    }

}
