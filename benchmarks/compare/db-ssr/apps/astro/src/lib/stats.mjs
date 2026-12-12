import fs from "node:fs";

const start = Date.now();

function readProcMemory() {
  try {
    const raw = fs.readFileSync("/proc/self/status", "utf8");
    let rss = 0;
    let hwm = 0;
    for (const line of raw.split("\n")) {
      if (line.startsWith("VmRSS:")) rss = Number.parseInt(line.split(/\s+/)[1] || "0", 10) * 1024;
      if (line.startsWith("VmHWM:")) hwm = Number.parseInt(line.split(/\s+/)[1] || "0", 10) * 1024;
    }
    return { rss, hwm };
  } catch {
    const mu = process.memoryUsage();
    return { rss: mu.rss, hwm: mu.rss };
  }
}

function readProcCPU() {
  try {
    const raw = fs.readFileSync("/proc/self/stat", "utf8");
    const close = raw.lastIndexOf(")");
    const fields = raw.slice(close + 2).trim().split(/\s+/);
    const utime = Number.parseInt(fields[11] || "0", 10) * 10;
    const stime = Number.parseInt(fields[12] || "0", 10) * 10;
    return { userMs: utime, sysMs: stime };
  } catch {
    const cu = process.cpuUsage();
    return { userMs: Math.round(cu.user / 1000), sysMs: Math.round(cu.system / 1000) };
  }
}

export function collectStats(stack) {
  const { rss, hwm } = readProcMemory();
  const { userMs, sysMs } = readProcCPU();
  const mu = process.memoryUsage();
  return {
    stack,
    rss_bytes: rss,
    hwm_bytes: hwm,
    cpu_user_ms: userMs,
    cpu_sys_ms: sysMs,
    heap_alloc_bytes: mu.heapUsed,
    heap_inuse_bytes: mu.heapTotal,
    total_alloc_bytes: 0,
    mallocs: 0,
    num_gc: 0,
    goroutines: 0,
    uptime_ms: Date.now() - start,
  };
}
