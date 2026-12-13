import fs from "node:fs";
import v8 from "node:v8";

const startTime = Date.now();

function parseProcKB(line: string): number {
  const parts = line.trim().split(/\s+/);
  if (parts.length < 2) return 0;
  const kb = Number.parseInt(parts[1], 10);
  return Number.isFinite(kb) ? kb * 1024 : 0;
}

function readProcMemory(): { rss: number; hwm: number } {
  try {
    const raw = fs.readFileSync("/proc/self/status", "utf8");
    let rss = 0;
    let hwm = 0;
    for (const line of raw.split("\n")) {
      if (line.startsWith("VmRSS:")) rss = parseProcKB(line);
      else if (line.startsWith("VmHWM:")) hwm = parseProcKB(line);
    }
    return { rss, hwm };
  } catch {
    const m = process.memoryUsage();
    return { rss: m.rss, hwm: m.rss };
  }
}

function readProcCPU(): { userMs: number; sysMs: number } {
  try {
    const raw = fs.readFileSync("/proc/self/stat", "utf8");
    const idx = raw.lastIndexOf(")");
    if (idx < 0) return { userMs: 0, sysMs: 0 };
    const fields = raw.slice(idx + 2).trim().split(/\s+/);
    const utime = Number.parseInt(fields[11] || "0", 10);
    const stime = Number.parseInt(fields[12] || "0", 10);
    return {
      userMs: Math.floor((utime * 1000) / 100),
      sysMs: Math.floor((stime * 1000) / 100),
    };
  } catch {
    const u = process.cpuUsage();
    return {
      userMs: Math.floor(u.user / 1000),
      sysMs: Math.floor(u.system / 1000),
    };
  }
}

export function collectBenchStats() {
  const mem = process.memoryUsage();
  const heap = v8.getHeapStatistics();
  const procMem = readProcMemory();
  const procCPU = readProcCPU();
  return {
    stack: "nextjs",
    rss_bytes: procMem.rss || mem.rss,
    hwm_bytes: procMem.hwm || mem.rss,
    cpu_user_ms: procCPU.userMs,
    cpu_sys_ms: procCPU.sysMs,
    heap_alloc_bytes: mem.heapUsed,
    heap_inuse_bytes: mem.heapTotal,
    total_alloc_bytes: heap.total_heap_size,
    mallocs: 0,
    num_gc: 0,
    goroutines: 0,
    uptime_ms: Date.now() - startTime,
  };
}
