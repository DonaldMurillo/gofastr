import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { selectReportStacks } from "../../harness/browser/harness-checks.mjs";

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

function countAppLOCAndDeps(fullUIDir, stack) {
  const appDir = path.join(fullUIDir, "apps", stack);
  let loc = 0;
  let files = 0;
  function walk(d) {
    if (!fs.existsSync(d)) return;
    for (const ent of fs.readdirSync(d, { withFileTypes: true })) {
      if (ent.name === "node_modules" || ent.name === ".next" || ent.name === "dist" || ent.name === ".astro" || ent.name === ".gofastr") continue;
      const p = path.join(d, ent.name);
      if (ent.isDirectory()) walk(p);
      else if (/\.(go|ts|tsx|astro|js|mjs|css)$/.test(ent.name) && !ent.name.endsWith(".min.js") && !ent.name.endsWith("_test.go") && !ent.name.endsWith(".gen.go") && ent.name !== "app.css") {
        files++;
        const text = fs.readFileSync(p, "utf8");
        loc += text.split("\n").filter((l) => l.trim().length > 0).length;
      }
    }
  }
  walk(appDir);
  let npmDeps = 0;
  const pkgPath = path.join(appDir, "package.json");
  if (fs.existsSync(pkgPath)) {
    const pkg = readJSON(pkgPath);
    npmDeps = Object.keys(pkg.dependencies || {}).length + Object.keys(pkg.devDependencies || {}).length;
  }
  return { loc, files, npmDeps };
}

function main() {
  const { dir, out } = parseArgs(process.argv);
  if (!dir) {
    console.error("usage: node report-full.mjs --dir <results-dir> [--out <REPORT.md>]");
    process.exit(2);
  }

  const fullUIDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
  const meta = readJSON(path.join(dir, "env.json")) || {};
  const allStacks = ["gofastr", "htmx", "nextjs", "astro"];
  const stacks = selectReportStacks(
    meta,
    allStacks,
    (s) =>
      fs.existsSync(path.join(dir, `${s}.load.json`)) ||
      fs.existsSync(path.join(dir, `${s}.browser-loopback.json`))
  );

  const data = Object.fromEntries(
    stacks.map((s) => {
      const build = readJSON(path.join(dir, `${s}.build.json`));
      const fallbackCode = countAppLOCAndDeps(fullUIDir, s);
      const code = {
        loc: Number.isFinite(build?.loc) ? build.loc : fallbackCode.loc,
        files: Number.isFinite(build?.files) ? build.files : fallbackCode.files,
        npmDeps: Number.isFinite(build?.npm_deps) ? build.npm_deps : fallbackCode.npmDeps,
      };
      return [
        s,
        {
          build,
          load: readJSON(path.join(dir, `${s}.load.json`)),
          loopback: readJSON(path.join(dir, `${s}.browser-loopback.json`)),
          mobile4g: readJSON(path.join(dir, `${s}.browser-mobile4g.json`)),
          code,
        },
      ];
    })
  );

  const lines = [];
  lines.push("# PulseBench Full-UI Comparative Benchmark Report");
  lines.push("");
  lines.push(`- **Timestamp:** ${meta.timestamp || new Date().toISOString()}`);
  lines.push(`- **Runtime constraint:** ${meta.constraint || "1 vCPU / 1 GiB RAM (no swap)"}`);
  lines.push(`- **Runner:** ${meta.runtime || "unknown"}`);
  lines.push(`- **Host:** ${meta.host || "unknown"}`);
  if (meta.git_sha) lines.push(`- **Commit:** \`${meta.git_sha}\``);
  lines.push("");

  // 1. Build, Dependencies & Server Footprint
  lines.push("## 1. Build, Code Footprint & Server Resources (1 vCPU / 1 GiB)");
  lines.push("");
  lines.push("| Stack | Direct npm deps | App LOC | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |");
  lines.push("|---|---:|---:|---:|---:|---:|---:|---:|---:|");
  for (const s of stacks) {
    const b = data[s].build;
    const l = data[s].load;
    const c = data[s].code;
    lines.push(
      `| **${s}** | ${c.npmDeps} | ${c.loc} | ${b ? `${(b.build_ms / 1000).toFixed(1)} s` : "—"} | ${b ? fmtBytes(b.artifact_bytes) : "—"} | ${l ? `${l.ready_ms} ms` : "—"} | ${l ? fmtBytes(l.idle_stats?.rss_bytes) : "—"} | ${l ? fmtBytes(l.final_stats?.hwm_bytes || l.final_stats?.rss_bytes) : "—"} | ${l ? fmtBytes(l.final_stats?.heap_alloc_bytes) : "—"} |`
    );
  }
  lines.push("");

  // 2. UI-Side First Load (Loopback & Throttled 4G)
  for (const [profileKey, title] of [
    ["loopback", "2. UI-Side First Load (`/`) — Loopback (Chromium CDP)"],
    ["mobile4g", "3. UI-Side First Load (`/`) — Throttled 4G Mobile (1.6 Mbps / 150 ms RTT)"],
  ]) {
    lines.push(`## ${title}`);
    lines.push("");
    lines.push("| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |");
    lines.push("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|");
    for (const s of stacks) {
      const m = data[s][profileKey]?.median?.first_load;
      if (!m) continue;
      lines.push(
        `| **${s}** | ${m.requests} | ${fmtBytes(m.transfer_bytes)} | ${fmtBytes(m.html_bytes)} | ${fmtBytes(m.css_bytes)} | ${fmtBytes(m.js_bytes)} | ${fmtNum(m.css_unused_pct)}% | ${fmtNum(m.js_unused_pct)}% | ${fmtNum(m.fcp_ms)} ms | ${fmtNum(m.load_ms)} ms | ${fmtNum(m.tbt_ms)} ms | ${fmtNum(m.script_ms)} ms | ${fmtNum(m.layout_ms)} ms | ${fmtBytes(m.js_heap_used_bytes)} | ${m.dom_nodes} |`
      );
    }
    lines.push("");
  }

  // 4. Rich UI Behaviors, Accessibility & Navigation Deltas (Loopback + 4G totals)
  lines.push("## 4. Rich UI Behaviors, Accessibility & Navigation Deltas (Loopback)");
  lines.push("");
  lines.push("| Stack | Theme toggle | Cmd Palette | `/` → `/catalog` | Confirm Modal + Toast | `/catalog` → `/items/{id}` | Tabs (ArrowRight) + Disclosure + Copy | Settings Invalid Focus | Shell kept? | Journey Total (Loopback) | Journey Total (4G Load) |");
  lines.push("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|");
  for (const s of stacks) {
    const m = data[s].loopback?.median;
    const m4g = data[s].mobile4g?.median;
    if (!m) continue;
    const shellAll =
      m.nav_catalog.shell_preserved &&
      m.catalog_filter_paginate.shell_preserved &&
      m.nav_item.shell_preserved &&
      m.nav_settings.shell_preserved;
    const cell = (step) => `${fmtBytes(step.transfer_bytes)} (${step.requests}r, ${fmtNum(step.duration_ms, 0)}ms)`;
    const a11yConfirm = `escFocus=${m.confirm_dialog.focus_restored_on_escape ? "✓" : "✗"}, toast=${m.confirm_dialog.toast_shown ? "✓" : "✗"}`;
    const errFocus = m.settings_invalid.focus_moved_to_invalid ? "✓" : "✗";
    const clientSummary = `${m.client_controls.requests}r (${fmtNum(m.client_controls.duration_ms, 0)}ms)`;
    let m4gNavMed = null;
    if (data[s].mobile4g?.iterations?.length) {
      const sums = data[s].mobile4g.iterations
        .map((it) => it.nav_catalog.duration_ms + it.nav_item.duration_ms + it.nav_settings.duration_ms)
        .sort((a, b) => a - b);
      const mid = Math.floor(sums.length / 2);
      m4gNavMed = sums.length % 2 ? sums[mid] : (sums[mid - 1] + sums[mid]) / 2;
    }
    const m4gSummary = m4g ? `${fmtBytes(m4g.totals.transfer_bytes)} (nav ${fmtNum(m4gNavMed ?? m4g.nav_catalog.duration_ms, 0)}ms)` : "—";
    lines.push(
      `| **${s}** | ${m.cmd_palette.theme_requests}r (${fmtNum(m.cmd_palette.theme_ms, 0)}ms) | ${fmtBytes(m.cmd_palette.transfer_bytes)} (${fmtNum(m.cmd_palette.palette_ms, 0)}ms) | ${cell(m.nav_catalog)} | ${a11yConfirm} | ${cell(m.nav_item)} | ${clientSummary} | ${errFocus} | ${shellAll ? "yes" : "no"} | ${fmtBytes(m.totals.transfer_bytes)} (${m.totals.requests}r) | ${m4gSummary} |`
    );
  }
  lines.push("");

  // 4b. Navigation Breakdown: Painted vs. Behaviours Attached vs. Network Quiet
  const hasNavPhases = stacks.some((s) =>
    Number.isFinite(data[s].loopback?.median?.nav_catalog?.painted_ms) ||
    Number.isFinite(data[s].mobile4g?.median?.nav_catalog?.painted_ms)
  );
  if (hasNavPhases) {
    for (const [profileKey, title] of [
      ["loopback", "4a. Navigation Phases (Painted / Behaviours / Quiet) — Loopback"],
      ["mobile4g", "4b. Navigation Phases (Painted / Behaviours / Quiet) — Throttled 4G"],
    ]) {
      lines.push(`## ${title}`);
      lines.push("");
      lines.push("| Stack | Step | Painted | Behaviours | Quiet | Reqs (pre-paint / total) | CSS reqs | Wire |");
      lines.push("|---|---|---:|---:|---:|---:|---:|---:|");
      for (const s of stacks) {
        const m = data[s][profileKey]?.median;
        if (!m) continue;
        for (const [key, label] of [
          ["nav_catalog", "`/` → `/catalog`"],
          ["nav_item", "`/catalog` → `/items/{id}`"],
          ["nav_settings", "`→ /settings`"],
        ]) {
          const st = m[key];
          if (!st || !Number.isFinite(st.painted_ms)) continue;
          const reqCol = Number.isFinite(st.before_paint_reqs)
            ? `${st.before_paint_reqs} / ${st.requests}`
            : String(st.requests);
          const cssCol = Number.isFinite(st.css_reqs) ? String(st.css_reqs) : "—";
          lines.push(
            `| **${s}** | ${label} | ${fmtNum(st.painted_ms, 0)} ms | ${fmtNum(st.behaviours_ms, 0)} ms | ${fmtNum(st.quiet_ms ?? st.duration_ms, 0)} ms | ${reqCol} | ${cssCol} | ${fmtBytes(st.transfer_bytes)} |`
          );
        }
      }
      lines.push("");
    }
  }

  // 5. Sustained Constrained Server Load
  lines.push("## 5. Sustained Constrained Server Load (1 vCPU / 1 GiB)");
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
