import fs from "node:fs";
import path from "node:path";
import { selectReportStacks } from "./harness-checks.mjs";

function parseArgs(argv) {
  const args = { dir: "", out: "" };
  for (let i = 2; i < argv.length; i++) {
    if (argv[i] === "--dir") { args.dir = argv[i + 1]; i++; }
    else if (argv[i] === "--out") { args.out = argv[i + 1]; i++; }
  }
  return args;
}

function readJSON(p) {
  if (!fs.existsSync(p)) return null;
  return JSON.parse(fs.readFileSync(p, "utf8").replace(/^\uFEFF/, ""));
}

function fmtBytes(b) {
  if (!Number.isFinite(b) || b <= 0) return "—";
  if (b < 1024) return `${Math.round(b)} B`;
  if (b < 1024 * 1024) return `${(b / 1024).toFixed(1)} KiB`;
  return `${(b / (1024 * 1024)).toFixed(2)} MiB`;
}

function fmtNum(n, digits = 1) {
  if (!Number.isFinite(n)) return "—";
  return n.toFixed(digits);
}

function main() {
  const { dir, out } = parseArgs(process.argv);
  if (!dir) {
    console.error("usage: node report.mjs --dir <results-dir> [--out <REPORT.md>]");
    process.exit(2);
  }

  const meta = readJSON(path.join(dir, "env.json")) || {};
  const stacks = selectReportStacks(
    meta,
    ["gofastr", "htmx", "nextjs"],
    (s) =>
      fs.existsSync(path.join(dir, `${s}.load.json`)) ||
      fs.existsSync(path.join(dir, `${s}.browser.json`))
  );

  const data = Object.fromEntries(
    stacks.map((s) => [
      s,
      {
        build: readJSON(path.join(dir, `${s}.build.json`)),
        load: readJSON(path.join(dir, `${s}.load.json`)),
        browser: readJSON(path.join(dir, `${s}.browser.json`)),
      },
    ])
  );

  const lines = [];
  lines.push("# PulseBench Comparative Benchmark Report");
  lines.push("");
  lines.push(`- **Timestamp:** ${meta.timestamp || new Date().toISOString()}`);
  lines.push(`- **Runtime constraint:** ${meta.constraint || "1 vCPU / 1 GiB RAM (no swap)"}`);
  lines.push(`- **Runner:** ${meta.runtime || "unknown"}`);
  lines.push(`- **Host:** ${meta.host || "unknown"}`);
  if (meta.git_sha) lines.push(`- **Commit:** \`${meta.git_sha}\``);
  lines.push("");

  // 1. Build & Footprint
  lines.push("## 1. Build, Artifact & Server Footprint (1 vCPU / 1 GiB)");
  lines.push("");
  lines.push("| Stack | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |");
  lines.push("|---|---:|---:|---:|---:|---:|---:|");
  for (const s of stacks) {
    const b = data[s].build;
    const l = data[s].load;
    const buildSec = b ? `${(b.build_ms / 1000).toFixed(1)} s` : "—";
    const artSize = b ? fmtBytes(b.artifact_bytes) : "—";
    const ready = l ? `${l.ready_ms} ms` : "—";
    const idleRss = l ? fmtBytes(l.idle_stats?.rss_bytes) : "—";
    const peakRss = l ? fmtBytes(l.final_stats?.hwm_bytes || l.final_stats?.rss_bytes) : "—";
    const heap = l ? fmtBytes(l.final_stats?.heap_alloc_bytes) : "—";
    lines.push(`| **${s}** | ${buildSec} | ${artSize} | ${ready} | ${idleRss} | ${peakRss} | ${heap} |`);
  }
  lines.push("");

  // 2. Real Chromium Browser: First Load & Coverage
  lines.push("## 2. Browser First Load (`/`) & Runtime Tree-Shaking (Chromium CDP)");
  lines.push("");
  lines.push("Medians across cold browser contexts (empty cache, gzip enabled).");
  lines.push("");
  lines.push("| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load |");
  lines.push("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|");
  for (const s of stacks) {
    const m = data[s].browser?.median?.first_load;
    if (!m) continue;
    lines.push(
      `| **${s}** | ${m.requests} | ${fmtBytes(m.transfer_bytes)} | ${fmtBytes(m.html_bytes)} | ${fmtBytes(m.css_bytes)} | ${fmtBytes(m.js_bytes)} | ${fmtNum(m.css_unused_pct)}% | ${fmtNum(m.js_unused_pct)}% | ${fmtNum(m.fcp_ms)} ms | ${fmtNum(m.load_ms)} ms |`
    );
  }
  lines.push("");

  // 3. Browser Navigation Deltas & Interactivity
  lines.push("## 3. Browser Navigation Deltas & Interactive Journey (Chromium CDP)");
  lines.push("");
  lines.push("| Stack | `/` → `/catalog` | Filter + Page 2 | Favorite toggle | `/catalog` → `/items/{id}` | Tabs + Disclosure (client) | → `/settings` | Settings valid submit | Shell preserved? | Journey total |");
  lines.push("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|");
  for (const s of stacks) {
    const m = data[s].browser?.median;
    if (!m) continue;
    const cell = (step) => `${fmtBytes(step.transfer_bytes)} (${step.requests}r, ${fmtNum(step.duration_ms, 0)}ms)`;
    const shellAll = m.nav_catalog.shell_preserved && m.nav_item.shell_preserved && m.nav_settings.shell_preserved;
    lines.push(
      `| **${s}** | ${cell(m.nav_catalog)} | ${cell(m.catalog_filter_paginate)} | ${cell(m.favorite_toggle)} | ${cell(m.nav_item)} | ${m.client_controls.requests}r (${fmtNum(m.client_controls.duration_ms, 0)}ms) | ${cell(m.nav_settings)} | ${cell(m.settings_valid)} | ${shellAll ? "yes" : "no"} | ${fmtBytes(m.totals.transfer_bytes)} (${m.totals.requests}r) |`
    );
  }
  lines.push("");

  // 4. Constrained Server Throughput, Latency, CPU & Allocations
  lines.push("## 4. Sustained Constrained Load (1 vCPU / 1 GiB)");
  lines.push("");
  const workloadNames = data[stacks[0]]?.load?.workloads?.map((w) => w.name) || [];
  for (const wName of workloadNames) {
    lines.push(`### Workload: \`${wName}\``);
    lines.push("");
    lines.push("| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |");
    lines.push("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|");
    for (const s of stacks) {
      const w = data[s].load?.workloads?.find((x) => x.name === wName);
      if (!w) continue;
      const cpu = w.cpu_user_ms_per_1k_req + w.cpu_sys_ms_per_1k_req;
      const alloc = w.alloc_bytes_per_req > 0 ? fmtBytes(w.alloc_bytes_per_req) : "—";
      const mallocs = w.mallocs_per_req > 0 ? fmtNum(w.mallocs_per_req, 0) : "—";
      const gc = w.mallocs_per_req > 0 ? String(w.delta_gc) : "—";
      lines.push(
        `| **${s}** | ${fmtNum(w.rps)} | ${fmtNum(w.p50_ms, 2)} ms | ${fmtNum(w.p95_ms, 2)} ms | ${fmtNum(w.p99_ms, 2)} ms | ${fmtBytes(w.avg_wire_bytes)} | ${fmtNum(cpu, 1)} ms | ${alloc} | ${mallocs} | ${gc} | ${fmtBytes(w.end_hwm_bytes || w.end_rss_bytes)} | ${w.errors} |`
      );
    }
    lines.push("");
  }

  const md = lines.join("\n") + "\n";
  if (out) {
    fs.writeFileSync(out, md);
    console.log(`Wrote ${out}`);
  } else {
    console.log(md);
  }
}

main();
