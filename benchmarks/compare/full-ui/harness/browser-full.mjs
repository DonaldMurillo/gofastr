import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import {
  waitForNetworkQuiet,
  matchesEndpoint,
  matchesCurrentBreadcrumb,
  collectVisibleToastTexts,
  hasNewVisibleToast,
  computePostFCPTBT,
  verifyCatalogPostArchiveState,
  isIgnorableBenchmarkUrl,
  summarizeStepRequests,
} from "../../harness/browser/harness-checks.mjs";

// Reuse playwright-core installed in benchmarks/compare/harness/browser/node_modules
const require = createRequire(import.meta.url);
const { chromium } = require("../../harness/browser/node_modules/playwright-core");

function parseArgs(argv) {
  const args = {
    base: "http://127.0.0.1:18080",
    stack: "gofastr",
    runs: 3,
    profile: "loopback", // loopback | mobile4g
    out: "",
  };
  for (let i = 2; i < argv.length; i++) {
    const k = argv[i];
    const v = argv[i + 1];
    if (k === "--base") { args.base = v; i++; }
    else if (k === "--stack") { args.stack = v; i++; }
    else if (k === "--runs") { args.runs = Number.parseInt(v, 10) || 3; i++; }
    else if (k === "--profile") { args.profile = v; i++; }
    else if (k === "--out") { args.out = v; i++; }
  }
  return args;
}

function findChromeExecutable() {
  if (process.env.CHROME_PATH && fs.existsSync(process.env.CHROME_PATH)) {
    return process.env.CHROME_PATH;
  }
  const candidates = [
    "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
    "C:\\Program Files (x86)\\Google\\Chrome\\Application\\chrome.exe",
    "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
    "C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe",
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/usr/bin/google-chrome",
    "/usr/bin/chromium",
    "/usr/bin/chromium-browser",
  ];
  for (const p of candidates) {
    if (fs.existsSync(p)) return p;
  }
  return undefined;
}

function classifyAsset(mime, url) {
  const m = (mime || "").toLowerCase();
  const u = (url || "").toLowerCase();
  if (m.includes("text/html") || u.endsWith(".html")) return "html";
  if (m.includes("text/css") || u.includes(".css")) return "css";
  if (m.includes("javascript") || u.includes(".js")) return "js";
  return "other";
}

function median(values) {
  const nums = values.filter((v) => typeof v === "number" && Number.isFinite(v)).sort((a, b) => a - b);
  if (nums.length === 0) return 0;
  const mid = Math.floor(nums.length / 2);
  return nums.length % 2 === 1 ? nums[mid] : (nums[mid - 1] + nums[mid]) / 2;
}

function round(n, digits = 2) {
  const p = 10 ** digits;
  return Math.round(n * p) / p;
}

async function resetServer(base) {
  let resp;
  try {
    resp = await fetch(`${base}/__bench/reset`, { method: "POST" });
  } catch (err) {
    throw new Error(`POST ${base}/__bench/reset failed: ${err.message}`);
  }
  if (!resp.ok) {
    throw new Error(`POST ${base}/__bench/reset returned HTTP ${resp.status}`);
  }
}

async function getPerfMetrics(cdp) {
  const { metrics } = await cdp.send("Performance.getMetrics");
  const m = Object.fromEntries(metrics.map((x) => [x.name, x.value]));
  return {
    script_ms: round((m.ScriptDuration || 0) * 1000),
    layout_ms: round((m.LayoutDuration || 0) * 1000),
    recalc_style_ms: round((m.RecalcStyleDuration || 0) * 1000),
    task_ms: round((m.TaskDuration || 0) * 1000),
    js_heap_used_bytes: Math.round(m.JSHeapUsedSize || 0),
    dom_nodes: Math.round(m.Nodes || 0),
  };
}

async function runSingleIteration(browser, base, profile, stack) {
  await resetServer(base);

  const context = await browser.newContext({
    viewport: { width: 1280, height: 800 },
    permissions: ["clipboard-read", "clipboard-write"],
  });

  // Record Long Task timings so TBT can be bounded strictly to the post-FCP window
  await context.addInitScript(() => {
    window.__pulseLongTaskEntries = [];
    try {
      const obs = new PerformanceObserver((list) => {
        for (const entry of list.getEntries()) {
          window.__pulseLongTaskEntries.push({
            startTime: entry.startTime,
            duration: entry.duration,
          });
        }
      });
      obs.observe({ type: "longtask", buffered: true });
    } catch {
      // ignore if unsupported
    }
  });

  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);

  await cdp.send("Network.enable");
  await cdp.send("DOM.enable");
  await cdp.send("CSS.enable");
  await cdp.send("Performance.enable");
  await cdp.send("Profiler.enable");

  if (profile === "mobile4g") {
    // Standard 4G mobile profile: 1.6 Mbps down, 750 Kbps up, 150ms RTT
    await cdp.send("Network.emulateNetworkConditions", {
      offline: false,
      latency: 150,
      downloadThroughput: (1.6 * 1024 * 1024) / 8,
      uploadThroughput: (750 * 1024) / 8,
    });
  }

  const stylesheets = new Map();
  cdp.on("CSS.styleSheetAdded", (evt) => {
    stylesheets.set(evt.header.styleSheetId, {
      url: evt.header.sourceURL || "",
      length: evt.header.length || 0,
      isInline: Boolean(evt.header.isInline),
    });
  });

  const reqMeta = new Map();
  const reqStep = new Map();
  const reqRec = new Map();
  const inFlight = new Set();
  let lastActivityAt = Date.now();
  let stepNet = makeStepNet();
  function makeStepNet() {
    return {
      t0: performance.now(),
      requests: 0,
      failed_requests: 0,
      transfer_bytes: 0,
      html_bytes: 0,
      css_bytes: 0,
      js_bytes: 0,
      other_bytes: 0,
      request_log: [],
    };
  }
  function startStepNet() {
    stepNet = makeStepNet();
    return stepNet;
  }

  function formatInitiator(init) {
    if (!init) return "other";
    const frame = init.stack?.callFrames?.[0];
    if (init.type === "script" && frame) {
      const file = (frame.url || "").split("/").pop() || "";
      return `script:${frame.functionName || "<anon>"}@${file}:${(frame.lineNumber || 0) + 1}`;
    }
    if (init.url) {
      return `${init.type || "other"}:${init.url.split("/").pop()}`;
    }
    return init.type || "other";
  }

  cdp.on("Network.requestWillBeSent", (evt) => {
    const url = evt.request?.url || "";
    if (isIgnorableBenchmarkUrl(url)) return;
    if (evt.type === "EventSource" || evt.type === "WebSocket") return;
    lastActivityAt = Date.now();
    inFlight.add(evt.requestId);
    if (!reqStep.has(evt.requestId)) {
      stepNet.requests += 1;
      reqStep.set(evt.requestId, stepNet);
      const rec = {
        url: url.startsWith(base) ? url.slice(base.length) || "/" : url,
        method: evt.request?.method || "GET",
        type: evt.type || "Other",
        kind: classifyAsset("", url),
        status: null,
        bytes: 0,
        start_ms: round(Math.max(0, performance.now() - stepNet.t0)),
        end_ms: null,
        initiator: formatInitiator(evt.initiator),
      };
      reqRec.set(evt.requestId, rec);
      stepNet.request_log.push(rec);
    }
  });

  cdp.on("Network.responseReceived", (evt) => {
    if (isIgnorableBenchmarkUrl(evt.response.url)) return;
    if (reqStep.has(evt.requestId)) {
      lastActivityAt = Date.now();
    }
    const kind = classifyAsset(evt.response.mimeType, evt.response.url);
    reqMeta.set(evt.requestId, {
      url: evt.response.url,
      mime: evt.response.mimeType,
      status: evt.response.status,
      kind,
    });
    const rec = reqRec.get(evt.requestId);
    if (rec) {
      rec.status = evt.response.status;
      rec.kind = kind;
    }
  });

  cdp.on("Network.loadingFinished", (evt) => {
    const hadInFlight = inFlight.delete(evt.requestId);
    const targetNet = reqStep.get(evt.requestId);
    const meta = reqMeta.get(evt.requestId);
    const rec = reqRec.get(evt.requestId);
    reqStep.delete(evt.requestId);
    reqMeta.delete(evt.requestId);
    reqRec.delete(evt.requestId);
    if (hadInFlight || targetNet) {
      lastActivityAt = Date.now();
    }
    if (!targetNet || !meta) return;
    const bytes = Math.max(0, evt.encodedDataLength || 0);
    targetNet.transfer_bytes += bytes;
    const kind = meta.kind || classifyAsset(meta.mime, meta.url);
    targetNet[`${kind}_bytes`] += bytes;
    if (rec) {
      rec.bytes = bytes;
      rec.end_ms = round(Math.max(0, performance.now() - targetNet.t0));
    }
  });

  cdp.on("Network.loadingFailed", (evt) => {
    const hadInFlight = inFlight.delete(evt.requestId);
    const targetNet = reqStep.get(evt.requestId);
    const rec = reqRec.get(evt.requestId);
    reqStep.delete(evt.requestId);
    reqMeta.delete(evt.requestId);
    reqRec.delete(evt.requestId);
    if (hadInFlight || targetNet) {
      lastActivityAt = Date.now();
    }
    if (targetNet) {
      targetNet.failed_requests += 1;
    }
    if (rec) {
      rec.status = 0;
      rec.end_ms = round(Math.max(0, performance.now() - targetNet.t0));
    }
  });

  async function settle() {
    const maxMs = profile === "mobile4g" ? 8000 : 3000;
    await waitForNetworkQuiet({
      getInFlight: () => inFlight.size,
      getLastActivityAt: () => lastActivityAt,
      sleep: (ms) => page.waitForTimeout(ms),
      quietMs: 120,
      maxMs,
      url: page.url(),
    });
  }

  async function waitUntil(fn, timeoutMs = 15000) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      if (await fn()) return;
      await page.waitForTimeout(15);
    }
    throw new Error(`waitUntil timed out after ${timeoutMs}ms (url=${page.url()})`);
  }

  async function waitForStyledPaint(destSelector, styleKind) {
    await waitUntil(async () => {
      return page.evaluate(({ sel, kind }) => {
        const el = document.querySelector(sel);
        if (!el) return false;
        const rect = el.getBoundingClientRect();
        if (rect.width <= 0 || rect.height <= 0) return false;
        const st = window.getComputedStyle(el);
        if (st.display === "none" || st.visibility === "hidden" || Number.parseFloat(st.opacity) <= 0) return false;
        if (kind === "table") {
          const cell = el.querySelector("th, td");
          if (!cell) return false;
          const cs = window.getComputedStyle(cell);
          const pad = Number.parseFloat(cs.paddingLeft) + Number.parseFloat(cs.paddingTop);
          const styledBorder =
            (st.borderTopStyle !== "none" && Number.parseFloat(st.borderTopWidth) > 0) ||
            (cs.borderBottomStyle !== "none" && Number.parseFloat(cs.borderBottomWidth) > 0);
          return pad >= 8 && styledBorder;
        }
        if (kind === "tabs") {
          const tab = el.querySelector('[role="tab"]');
          if (!tab) return false;
          const ts = window.getComputedStyle(tab);
          const list = tab.parentElement ? window.getComputedStyle(tab.parentElement) : null;
          return (
            Number.parseFloat(ts.paddingLeft) > 0 ||
            Number.parseFloat(ts.paddingTop) > 0 ||
            (list && (list.display.includes("flex") || list.display.includes("grid")))
          );
        }
        if (kind === "form") {
          const inp = el.querySelector("input, select, button");
          if (!inp) return false;
          const is = window.getComputedStyle(inp);
          return Number.parseFloat(is.paddingLeft) > 0 || Number.parseFloat(is.borderTopWidth) > 0;
        }
        return true;
      }, { sel: destSelector, kind: styleKind });
    });
    // Wait one animation frame so the styled layout has actually been presented.
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => r())));
  }

  async function waitForBehavioursAttached(probeSelector) {
    await waitUntil(async () => {
      return page.evaluate(({ stackName, probeSel }) => {
        if (stackName === "gofastr") {
          const G = window.__gofastr;
          if (!G || !G.loadedModules) return false;
          const loaded = G.loadedModules;
          const coreMarkers = [
            ["rpc", "[data-cui-rpc],[data-kiln-tool]"],
            ["widgethelpers", "[data-cui-fill-input],[data-cui-tick-elapsed],[data-cui-persist-storage],[data-cui-charcount-source],[data-cui-clear-on-esc],form[data-cui-submit-on-enter],[data-cui-disable-when-invalid]"],
            ["computed", "[data-cui-computed]"],
            ["compute", "[data-cui-compute]"],
            ["popover", "[data-cui-popover-anchor]"],
            ["textarea", "textarea[data-cui-autogrow]"],
            ["dragdismiss", '[data-cui-drag-dismiss="true"]'],
            ["dropdown", "[data-cui-dropdown-wrap]"],
            ["reveal", "[data-cui-reveal]"],
            ["animate", "[data-cui-animate-signal]"],
            ["poll", "[data-cui-poll]"],
          ];
          for (const [name, sel] of coreMarkers) {
            if (document.querySelector(sel) && !loaded[name]) return false;
          }
          const beh = window.__gofastr_behaviors || {};
          for (const [name, desc] of Object.entries(beh)) {
            if (desc?.i) continue; // idle-loaded modules are non-blocking
            const sel = Array.isArray(desc?.s) ? desc.s.join(",") : "";
            if (!sel) continue;
            if (document.querySelector(sel)) {
              if (!loaded[name]) return false;
              for (const req of desc.r || []) {
                if (!loaded[req]) return false;
              }
            }
          }
          return true;
        }
        if (stackName === "astro") {
          return document.querySelectorAll("astro-island[ssr]").length === 0;
        }
        if (stackName === "htmx") {
          if (!window.htmx) return false;
          for (const el of document.querySelectorAll("[x-data]")) {
            if (!el._x_dataStack) return false;
          }
          return true;
        }
        if (stackName === "nextjs") {
          const el = probeSel ? document.querySelector(probeSel) : null;
          if (!el) return true;
          return Object.keys(el).some((k) => k.startsWith("__reactProps$") || k.startsWith("__reactFiber$"));
        }
        return true;
      }, { stackName: stack, probeSel: probeSelector });
    });
  }

  async function measureNavStep({ stepNet: net, trigger, destSelector, styleKind, probeSelector }) {
    const tStart = performance.now();
    net.t0 = tStart;
    await trigger();
    await waitForStyledPaint(destSelector, styleKind);
    const paintedMs = performance.now() - tStart;
    await waitForBehavioursAttached(probeSelector);
    const behavioursMs = performance.now() - tStart;
    await settle();
    const quietMs = performance.now() - tStart;
    const breakdown = summarizeStepRequests(net.request_log, paintedMs, behavioursMs);
    return {
      painted_ms: round(paintedMs),
      behaviours_ms: round(behavioursMs),
      quiet_ms: round(quietMs),
      duration_ms: round(quietMs),
      ...breakdown,
    };
  }

  async function markShell() {
    await page.evaluate(() => {
      window.__benchHeaderRef = document.querySelector("[data-bench-header]");
    });
  }

  async function getVisibleToastTexts() {
    const snapshots = await page.evaluate(() => {
      const boxInfo = (el) => {
        const st = window.getComputedStyle(el);
        return {
          hidden: Boolean(el.hidden),
          display: st.display,
          visibility: st.visibility,
          opacity: st.opacity,
        };
      };
      const snapshotTree = (node) => {
        if (node.nodeType === 3) {
          return { type: "text", text: node.nodeValue || "" };
        }
        if (node.nodeType !== 1) return null;
        const children = [];
        for (const child of Array.from(node.childNodes)) {
          const snap = snapshotTree(child);
          if (snap) children.push(snap);
        }
        return { type: "element", ...boxInfo(node), children };
      };
      const nodes = document.querySelectorAll(
        '[data-bench-toast], [data-sonner-toast], [data-hui-toast-item], #cui-toast-fallback'
      );
      return Array.from(nodes).map((el) => {
        const r = el.getBoundingClientRect();
        const ancestors = [];
        for (let cur = el; cur && cur.nodeType === 1; cur = cur.parentElement) {
          ancestors.push(boxInfo(cur));
        }
        return {
          width: r.width,
          height: r.height,
          ancestors,
          tree: snapshotTree(el),
        };
      });
    });
    return collectVisibleToastTexts(snapshots);
  }

  async function checkShellAndCrumbs(expectedCrumb) {
    const raw = await page.evaluate(() => {
      const header = document.querySelector("[data-bench-header]");
      const crumbsEl = document.querySelector("[data-bench-crumbs]");
      const currentEls = crumbsEl ? Array.from(crumbsEl.querySelectorAll('[aria-current="page"]')) : [];
      return {
        shell_preserved: Boolean(header && window.__benchHeaderRef && header === window.__benchHeaderRef),
        current_texts: currentEls.map((el) => el.textContent || ""),
      };
    });
    const m = matchesCurrentBreadcrumb(raw.current_texts, expectedCrumb);
    return {
      shell_preserved: raw.shell_preserved,
      crumbs_updated: m.ok,
      crumbs_text: m.text,
    };
  }

  // --- Step 1: First load (/) ---
  await cdp.send("CSS.startRuleUsageTracking");
  await cdp.send("Profiler.startPreciseCoverage", { callCount: false, detailed: true });

  const firstLoadNet = startStepNet();
  const t0 = performance.now();
  await page.goto(`${base}/`, { waitUntil: "load" });
  await settle();
  const firstLoadWallMs = performance.now() - t0;
  const firstPerf = await getPerfMetrics(cdp);

  const rawNavPerf = await page.evaluate(() => {
    const nav = performance.getEntriesByType("navigation")[0];
    const paints = performance.getEntriesByType("paint");
    const fcp = paints.find((p) => p.name === "first-contentful-paint");
    let cssRules = 0;
    for (const sheet of Array.from(document.styleSheets)) {
      try {
        cssRules += sheet.cssRules.length;
      } catch {
        // cross-origin
      }
    }
    return {
      ttfb_ms: nav ? nav.responseStart : 0,
      dom_content_loaded_ms: nav ? nav.domContentLoadedEventEnd : 0,
      load_ms: nav ? nav.loadEventEnd : 0,
      fcp_ms: fcp ? fcp.startTime : 0,
      long_task_entries: Array.isArray(window.__pulseLongTaskEntries) ? window.__pulseLongTaskEntries : [],
      css_rules: cssRules,
    };
  });
  const postFcpTbt = computePostFCPTBT(rawNavPerf.long_task_entries, rawNavPerf.fcp_ms);
  const navPerf = {
    ttfb_ms: rawNavPerf.ttfb_ms,
    dom_content_loaded_ms: rawNavPerf.dom_content_loaded_ms,
    load_ms: rawNavPerf.load_ms,
    fcp_ms: rawNavPerf.fcp_ms,
    tbt_ms: postFcpTbt.tbt_ms,
    long_tasks: postFcpTbt.long_tasks,
    css_rules: rawNavPerf.css_rules,
  };

  // CSS rule coverage on /
  const { ruleUsage } = await cdp.send("CSS.stopRuleUsageTracking");
  let cssTotalBytes = 0;
  let cssUsedBytes = 0;
  const sheetRanges = new Map();
  for (const r of ruleUsage) {
    if (!sheetRanges.has(r.styleSheetId)) sheetRanges.set(r.styleSheetId, []);
    sheetRanges.get(r.styleSheetId).push(r);
  }
  for (const [sheetId, info] of stylesheets.entries()) {
    let textLen = info.length;
    try {
      const { text } = await cdp.send("CSS.getStyleSheetText", { styleSheetId: sheetId });
      textLen = text.length;
    } catch {
      // fallback
    }
    cssTotalBytes += textLen;
    const usedRanges = (sheetRanges.get(sheetId) || [])
      .filter((r) => r.used)
      .sort((a, b) => a.startOffset - b.startOffset);
    let lastEnd = 0;
    for (const r of usedRanges) {
      const s = Math.max(r.startOffset, lastEnd);
      if (r.endOffset > s) {
        cssUsedBytes += r.endOffset - s;
        lastEnd = r.endOffset;
      }
    }
  }

  // V8 JS coverage on /
  const { result: jsCov } = await cdp.send("Profiler.takePreciseCoverage");
  await cdp.send("Profiler.stopPreciseCoverage");
  let jsTotalBytes = 0;
  let jsUsedBytes = 0;
  for (const entry of jsCov) {
    if (!entry.url || !entry.url.startsWith(base)) continue;
    const allRanges = [];
    let maxEnd = 0;
    for (const fn of entry.functions) {
      for (const r of fn.ranges) {
        if (r.endOffset > maxEnd) maxEnd = r.endOffset;
        allRanges.push(r);
      }
    }
    if (maxEnd === 0) continue;
    jsTotalBytes += maxEnd;
    const pointsSet = new Set([0, maxEnd]);
    for (const r of allRanges) {
      pointsSet.add(r.startOffset);
      pointsSet.add(r.endOffset);
    }
    const points = Array.from(pointsSet).sort((a, b) => a - b);
    for (let i = 0; i < points.length - 1; i++) {
      const s = points[i];
      const e = points[i + 1];
      if (e <= s) continue;
      let bestLen = Infinity;
      let bestCount = 0;
      for (const r of allRanges) {
        if (r.startOffset <= s && r.endOffset >= e) {
          const len = r.endOffset - r.startOffset;
          if (len < bestLen) {
            bestLen = len;
            bestCount = r.count;
          }
        }
      }
      if (bestCount > 0) jsUsedBytes += e - s;
    }
  }

  const firstLoadBase = {
    wall_ms: round(firstLoadWallMs),
    ttfb_ms: round(navPerf.ttfb_ms),
    fcp_ms: round(navPerf.fcp_ms),
    dom_content_loaded_ms: round(navPerf.dom_content_loaded_ms),
    load_ms: round(navPerf.load_ms),
    tbt_ms: round(navPerf.tbt_ms),
    long_tasks: navPerf.long_tasks,
    ...firstPerf,
    css_rules: navPerf.css_rules,
    css_total_bytes: cssTotalBytes,
    css_used_bytes: cssUsedBytes,
    css_unused_pct: cssTotalBytes > 0 ? round(((cssTotalBytes - cssUsedBytes) / cssTotalBytes) * 100) : 0,
    js_total_bytes: jsTotalBytes,
    js_used_bytes: jsUsedBytes,
    js_unused_pct: jsTotalBytes > 0 ? round(((jsTotalBytes - jsUsedBytes) / jsTotalBytes) * 100) : 0,
  };

  // --- Step 2: Theme Toggle + Command Palette on / ---
  const themeNet = startStepNet();
  const tTheme = performance.now();
  await page.click("[data-bench-theme-toggle]");
  await waitUntil(async () => {
    return page.evaluate(() => {
      const el = document.documentElement;
      return (
        el.classList.contains("dark") ||
        el.getAttribute("data-theme") === "dark" ||
        el.getAttribute("data-color-scheme") === "dark" ||
        el.style.colorScheme === "dark"
      );
    });
  });
  const themeMs = performance.now() - tTheme;
  await settle();
  if (themeNet.requests !== 0) {
    throw new Error(`theme toggle triggered ${themeNet.requests} network requests, want 0`);
  }

  // Command palette open, filter, close
  const cmdPaletteNet = startStepNet();
  const tCmd = performance.now();
  const cmdTrigger = page.locator("[data-bench-cmd-trigger] a, [data-bench-cmd-trigger] button, button[data-bench-cmd-trigger]").first();
  await cmdTrigger.click();
  const cmdInputSelector = '[data-bench-cmd-input], [data-bench-cmd-panel] input, [role="dialog"] input, dialog[open] input';
  await waitUntil(async () => (await page.locator(cmdInputSelector).first().isVisible().catch(() => false)));
  await page.locator(cmdInputSelector).first().fill("Gamma");
  await waitUntil(async () => {
    return page.evaluate(() => {
      const panel = document.querySelector('[data-bench-cmd-panel], [role="dialog"], dialog[open]');
      if (!panel) return false;
      const items = Array.from(panel.querySelectorAll('[role="option"], [cmdk-item], li a, li button'));
      const visible = items.filter((el) => {
        if (el.closest("[hidden]")) return false;
        const st = window.getComputedStyle(el);
        return st.display !== "none" && st.visibility !== "hidden" && el.getBoundingClientRect().height > 0;
      });
      if (visible.length === 0) return false;
      const texts = visible.map((el) => (el.textContent || "").toLowerCase());
      return texts.some((t) => t.includes("gamma")) && texts.every((t) => t.includes("gamma"));
    });
  });
  await page.keyboard.press("Escape");
  await waitUntil(async () => !(await page.locator(cmdInputSelector).first().isVisible().catch(() => false)));
  await settle();
  const cmdMs = performance.now() - tCmd;

  // --- Step 3: Navigate / -> /catalog ---
  await markShell();
  const navCatalogNet = startStepNet();
  const navCatalogTiming = await measureNavStep({
    stepNet: navCatalogNet,
    trigger: () => page.click('nav[data-bench-nav] a[href="/catalog"]'),
    destSelector: "[data-bench-table]",
    styleKind: "table",
    probeSelector: "[data-bench-fav]",
  });
  const navCatalogCheck = await checkShellAndCrumbs("Catalog");
  if (!navCatalogCheck.shell_preserved) {
    throw new Error("navigation to /catalog did not preserve <header> shell");
  }
  if (!navCatalogCheck.crumbs_updated) {
    throw new Error(`navigation to /catalog did not update breadcrumbs to Catalog (got ${JSON.stringify(navCatalogCheck.crumbs_text)})`);
  }

  // --- Step 4: Filter & Paginate on /catalog ---
  await markShell();
  const filterNet = startStepNet();
  const tFilter = performance.now();
  await page.fill('[data-bench-filter-form] input[name="q"]', "alpha");
  await page.click('[data-bench-filter-form] button[type="submit"]');
  await waitUntil(async () => {
    const t = (await page.locator("[data-bench-table]").textContent({ timeout: 500 }).catch(() => "")) || "";
    return t.includes("Alpha") && !t.includes("Beta Service");
  });
  await settle();
  const page1FirstFav = await page.locator("[data-bench-fav]").first().getAttribute("data-bench-fav");
  await page.click('[data-bench-pagination] a[href*="page=2"]');
  await waitUntil(async () => {
    if (!page.url().includes("page=2")) return false;
    const curFirst = await page.locator("[data-bench-fav]").first().getAttribute("data-bench-fav", { timeout: 500 }).catch(() => null);
    return Boolean(curFirst && curFirst !== page1FirstFav);
  });
  await settle();
  const filterMs = performance.now() - tFilter;
  const filterCheck = await checkShellAndCrumbs("Catalog");
  if (!filterCheck.shell_preserved) {
    throw new Error("catalog filter/pagination did not preserve <header> shell");
  }
  if (!filterCheck.crumbs_updated) {
    throw new Error(`catalog filter/pagination lost Catalog breadcrumb (got ${JSON.stringify(filterCheck.crumbs_text)})`);
  }

  // --- Step 5: Interactive favorite toggle (both star and unstar round-trip) ---
  const favNet = startStepNet();
  const firstFav = page.locator("[data-bench-fav]").first();
  const favId = await firstFav.getAttribute("data-bench-fav");
  const beforePressed = await firstFav.getAttribute("aria-pressed");
  const wantPressed = beforePressed === "true" ? "false" : "true";
  const tFav = performance.now();
  const favRespPromise = page.waitForResponse(
    (resp) => matchesEndpoint(resp.url(), resp.request().method(), base, `/api/items/${favId}/favorite`, "POST"),
    { timeout: 10000 }
  );
  await firstFav.click();
  const favResp = await favRespPromise;
  if (favResp.status() < 200 || favResp.status() >= 300) {
    throw new Error(`favorite POST for item ${favId} returned HTTP ${favResp.status()}, want 2xx`);
  }
  await waitUntil(async () => {
    const cur = await page.locator(`[data-bench-fav="${favId}"]`).first().getAttribute("aria-pressed", { timeout: 500 }).catch(() => null);
    return cur === wantPressed;
  });
  await settle();
  const favMs = performance.now() - tFav;

  // Verify the reverse direction (untoggle) in its own network bucket so favNet matches favMs 1:1
  const unfavVerifyNet = startStepNet();
  const unfavRespPromise = page.waitForResponse(
    (resp) => matchesEndpoint(resp.url(), resp.request().method(), base, `/api/items/${favId}/favorite`, "POST"),
    { timeout: 10000 }
  );
  await page.locator(`[data-bench-fav="${favId}"]`).first().click();
  const unfavResp = await unfavRespPromise;
  if (unfavResp.status() < 200 || unfavResp.status() >= 300) {
    throw new Error(`favorite untoggle POST for item ${favId} returned HTTP ${unfavResp.status()}, want 2xx`);
  }
  await waitUntil(async () => {
    const cur = await page.locator(`[data-bench-fav="${favId}"]`).first().getAttribute("aria-pressed", { timeout: 500 }).catch(() => null);
    return cur === beforePressed;
  });
  await settle();
  if (unfavVerifyNet.requests < 1 || unfavVerifyNet.failed_requests > 0) {
    throw new Error(`favorite untoggle network verification failed: ${JSON.stringify(unfavVerifyNet)}`);
  }

  // --- Step 6: Destructive Confirm Dialog (Escape cancel + focus restore, then Confirm + Toast) ---
  const confirmNet = startStepNet();
  const preArchiveUrl = new URL(page.url());
  if (
    preArchiveUrl.pathname !== "/catalog" ||
    preArchiveUrl.searchParams.get("q") !== "alpha" ||
    preArchiveUrl.searchParams.get("page") !== "2"
  ) {
    throw new Error(
      `unexpected pre-archive URL ${preArchiveUrl.pathname}${preArchiveUrl.search}, want /catalog with q=alpha&page=2`
    );
  }
  const beforeArchiveIds = await page.evaluate(() =>
    Array.from(document.querySelectorAll("[data-bench-item-link]")).map(
      (el) => el.getAttribute("data-bench-item-link") || ""
    )
  );
  const archBtn = page.locator("[data-bench-archive]").first();
  const archId = await archBtn.getAttribute("data-bench-archive");
  const tConfirm = performance.now();
  await archBtn.click();
  const dialogSelector = 'dialog[open], [data-bench-confirm-dialog], [role="alertdialog"]';
  await waitUntil(async () => (await page.locator(dialogSelector).first().isVisible().catch(() => false)));
  await page.keyboard.press("Escape");
  await waitUntil(async () => !(await page.locator(dialogSelector).first().isVisible().catch(() => false)));
  const focusRestored = await page.evaluate((id) => {
    const active = document.activeElement;
    return Boolean(active && active.getAttribute("data-bench-archive") === id);
  }, archId);
  if (!focusRestored) {
    throw new Error(`confirm dialog Escape did not restore focus to trigger [data-bench-archive="${archId}"]`);
  }

  // Open again and confirm
  await markShell();
  await archBtn.click();
  await waitUntil(async () => (await page.locator(dialogSelector).first().isVisible().catch(() => false)));
  const acceptSelector = 'dialog[open] [data-cui-confirm-part="accept-danger"], [data-bench-confirm-accept]';
  const beforeArchiveToasts = await getVisibleToastTexts();
  const archiveRespPromise = page.waitForResponse(
    (resp) => matchesEndpoint(resp.url(), resp.request().method(), base, `/api/items/${archId}/archive`, "POST"),
    { timeout: 10000 }
  );
  await page.locator(acceptSelector).first().click();
  const archiveResp = await archiveRespPromise;
  if (archiveResp.status() < 200 || archiveResp.status() >= 300) {
    throw new Error(`archive POST for item ${archId} returned HTTP ${archiveResp.status()}, want 2xx`);
  }
  await waitUntil(async () => hasNewVisibleToast(beforeArchiveToasts, await getVisibleToastTexts(), "archived"));
  await waitUntil(async () => (await page.locator(`[data-bench-archive="${archId}"]`).count()) === 0);
  await settle();
  const afterArchiveUrl = new URL(page.url());
  if (
    afterArchiveUrl.pathname !== "/catalog" ||
    afterArchiveUrl.searchParams.get("q") !== "alpha" ||
    afterArchiveUrl.searchParams.get("page") !== "2"
  ) {
    throw new Error(
      `archive did not preserve catalog query/page: before=${preArchiveUrl.pathname}${preArchiveUrl.search} after=${afterArchiveUrl.pathname}${afterArchiveUrl.search}`
    );
  }
  const postArchiveState = await page.evaluate(() => {
    const input = document.querySelector('[data-bench-filter-form] input[name="q"]');
    const activePage = document.querySelector('[data-bench-pagination] [aria-current="page"]');
    const ids = Array.from(document.querySelectorAll("[data-bench-item-link]")).map(
      (el) => el.getAttribute("data-bench-item-link") || ""
    );
    return {
      filterValue: input ? input.value : "",
      activePageText: activePage ? activePage.textContent || "" : "",
      afterIds: ids,
    };
  });
  const catalogVerify = verifyCatalogPostArchiveState({
    beforeIds: beforeArchiveIds,
    afterIds: postArchiveState.afterIds,
    archivedId: archId,
    filterValue: postArchiveState.filterValue,
    activePageText: postArchiveState.activePageText,
    wantQuery: "alpha",
    wantPage: 2,
  });
  if (!catalogVerify.ok) {
    throw new Error(`post-archive catalog state mismatch: ${catalogVerify.reason}`);
  }
  const archiveCheck = await checkShellAndCrumbs("Catalog");
  if (!archiveCheck.shell_preserved) {
    throw new Error("archive refresh did not preserve <header> shell");
  }
  if (!archiveCheck.crumbs_updated) {
    throw new Error(`archive refresh lost Catalog breadcrumb (got ${JSON.stringify(archiveCheck.crumbs_text)})`);
  }
  const confirmMs = performance.now() - tConfirm;

  // --- Step 7: Navigate /catalog -> /items/{id} + Chart + Keyboard Tabs + Disclosure + Copy ---
  await markShell();
  const firstItemLink = page.locator("[data-bench-item-link]").first();
  const expectedItemName = ((await firstItemLink.textContent()) || "").trim();
  const expectedItemHref = (await firstItemLink.getAttribute("href")) || "";
  const expectedItemId = expectedItemHref.split("/").filter(Boolean).pop() || "";
  const navItemNet = startStepNet();
  const navItemTiming = await measureNavStep({
    stepNet: navItemNet,
    trigger: () => firstItemLink.click(),
    destSelector: "[data-bench-tabs]",
    styleKind: "tabs",
    probeSelector: '[data-bench-tabs] [role="tab"]',
  });
  const navItemCheck = await checkShellAndCrumbs([expectedItemName, expectedItemId ? `Item #${expectedItemId}` : ""]);
  if (!navItemCheck.shell_preserved) {
    throw new Error("navigation to /items/{id} did not preserve <header> shell");
  }
  if (!navItemCheck.crumbs_updated) {
    throw new Error(
      `navigation to /items/${expectedItemId} did not update breadcrumbs to item ${JSON.stringify(expectedItemName)} (got ${JSON.stringify(navItemCheck.crumbs_text)})`
    );
  }
  const hasChartSVG = (await page.locator("[data-bench-chart] svg").count()) > 0;
  if (!hasChartSVG) {
    throw new Error("item detail page did not render an SVG chart inside [data-bench-chart]");
  }

  // Seed a distinct clipboard sentinel before the timed interaction so stale
  // clipboard content from warmup or earlier iterations cannot pass the check.
  const expectedSlug = await page.evaluate(() => {
    const el = document.getElementById("service-slug");
    return el ? (el.textContent || "").trim() : "";
  });
  if (!expectedSlug) {
    throw new Error("item detail page missing non-empty #service-slug element");
  }
  const clipboardSentinel = `__bench_sentinel_${Date.now()}_${Math.random().toString(36).slice(2)}`;
  await page.evaluate(async (s) => {
    await navigator.clipboard.writeText(s);
  }, clipboardSentinel);

  // Client-only controls: Keyboard ArrowRight on Tabs + Disclosure + Copy button
  const clientNet = startStepNet();
  const tClient = performance.now();
  const firstTab = page.locator('[data-bench-tabs] [role="tab"]').first();
  const secondTab = page.locator('[data-bench-tabs] [role="tab"]').nth(1);
  await firstTab.focus();
  await page.keyboard.press("ArrowRight");
  await waitUntil(async () => (await secondTab.getAttribute("aria-selected")) === "true");

  const discTrigger = page.locator("[data-bench-disclosure] summary, [data-bench-disclosure-trigger]").first();
  await discTrigger.click();
  await waitUntil(async () => {
    const el = page.locator("[data-bench-disclosure]").first();
    const hasOpen = (await el.getAttribute("open")) !== null;
    const dataOpen = (await el.getAttribute("data-open")) === "true";
    return hasOpen || dataOpen;
  });

  const copyBtn = page.locator("[data-bench-copy] button, button[data-bench-copy]").first();
  await copyBtn.click();
  await waitUntil(async () => {
    const txt = (await copyBtn.textContent()) || "";
    const state = (await copyBtn.getAttribute("data-copied")) || (await copyBtn.getAttribute("data-hui-copy-state")) || "";
    return txt.toLowerCase().includes("copied") || state === "true" || state === "copied";
  });
  const copiedText = await page.evaluate(async () => navigator.clipboard.readText());
  if (copiedText === clipboardSentinel || copiedText !== expectedSlug) {
    throw new Error(`copy button clipboard=${JSON.stringify(copiedText)}, want exact #service-slug ${JSON.stringify(expectedSlug)}`);
  }
  await settle();
  if (clientNet.requests !== 0) {
    throw new Error(`client-only controls (tabs/disclosure/copy) triggered ${clientNet.requests} network requests, want 0`);
  }
  const clientMs = performance.now() - tClient;

  // --- Step 8: Navigate -> /settings + Password toggle + Focus-on-Invalid + Valid Save + Toast ---
  await markShell();
  const navSettingsNet = startStepNet();
  const navSettingsTiming = await measureNavStep({
    stepNet: navSettingsNet,
    trigger: () => page.click('nav[data-bench-nav] a[href="/settings"]'),
    destSelector: "[data-bench-form]",
    styleKind: "form",
    probeSelector: '[data-bench-pw-toggle], [data-bench-pw] button, [data-bench-form] button[type="submit"]',
  });
  const navSettingsCheck = await checkShellAndCrumbs("Settings");
  if (!navSettingsCheck.shell_preserved) {
    throw new Error("navigation to /settings did not preserve <header> shell");
  }
  if (!navSettingsCheck.crumbs_updated) {
    throw new Error(`navigation to /settings did not update breadcrumbs to Settings (got ${JSON.stringify(navSettingsCheck.crumbs_text)})`);
  }

  // Password show/hide toggle (0 network requests)
  const pwToggleNet = startStepNet();
  const pwToggle = page.locator('[data-bench-pw-toggle], [data-bench-pw] button').first();
  const pwInput = page.locator('[data-bench-pw-input], [data-bench-pw] input').first();
  await pwToggle.click();
  await waitUntil(async () => (await pwInput.getAttribute("type")) === "text");
  await settle();
  if (pwToggleNet.requests !== 0) {
    throw new Error(`password toggle triggered ${pwToggleNet.requests} network requests, want 0`);
  }

  // Invalid submit -> verify HTTP 400 + error text + focus moved to invalid input
  const settingsInvalidNet = startStepNet();
  await page.fill('[data-bench-input="workspace_name"]', "");
  const tInvalid = performance.now();
  const invalidRespPromise = page.waitForResponse(
    (resp) => matchesEndpoint(resp.url(), resp.request().method(), base, "/api/settings", "POST"),
    { timeout: 10000 }
  );
  await page.click('[data-bench-form] button[type="submit"]');
  const invalidResp = await invalidRespPromise;
  if (invalidResp.status() !== 400) {
    throw new Error(`invalid settings submit returned HTTP ${invalidResp.status()}, want 400`);
  }
  await waitUntil(async () => {
    const txt = (await page.locator("main, body").first().textContent({ timeout: 500 }).catch(() => "")) || "";
    return txt.toLowerCase().includes("at least 3");
  });
  await settle();
  const invalidMs = performance.now() - tInvalid;
  const focusMovedToInvalid = await page.evaluate(() => {
    const el = document.activeElement;
    return Boolean(el && el.getAttribute("name") === "workspace_name");
  });
  if (!focusMovedToInvalid) {
    throw new Error("invalid settings submit did not move focus to workspace_name input");
  }

  // Valid submit -> verify HTTP 2xx + status + newly visible toast
  const settingsValidNet = startStepNet();
  await page.fill('[data-bench-input="workspace_name"]', "PulseBench Verified");
  const beforeSaveToasts = await getVisibleToastTexts();
  const tValid = performance.now();
  const validRespPromise = page.waitForResponse(
    (resp) => matchesEndpoint(resp.url(), resp.request().method(), base, "/api/settings", "POST"),
    { timeout: 10000 }
  );
  await page.click('[data-bench-form] button[type="submit"]');
  const validResp = await validRespPromise;
  if (validResp.status() < 200 || validResp.status() >= 300) {
    throw new Error(`valid settings submit returned HTTP ${validResp.status()}, want 2xx`);
  }
  await waitUntil(async () => {
    const loc = page.locator("[data-bench-form-status]");
    if ((await loc.count()) === 0) return false;
    const t = (await loc.first().textContent()) || "";
    return t.includes("PulseBench Verified");
  });
  await waitUntil(async () => hasNewVisibleToast(beforeSaveToasts, await getVisibleToastTexts(), "settings saved"));
  await settle();
  const validMs = performance.now() - tValid;

  const endPerf = await getPerfMetrics(cdp);
  await context.close();

  function finalizeNet(net) {
    const { t0: _t0, ...rest } = net;
    return rest;
  }

  // Materialize step results AFTER context close so all attributed completions
  // are reflected in both per-step metrics and journey totals.
  const firstLoad = { ...firstLoadBase, ...finalizeNet(firstLoadNet) };
  const cmdPalette = {
    theme_ms: round(themeMs),
    theme_requests: themeNet.requests,
    palette_ms: round(cmdMs),
    ...finalizeNet(cmdPaletteNet),
  };
  const navCatalog = {
    ...navCatalogTiming,
    ...finalizeNet(navCatalogNet),
    ...navCatalogCheck,
  };
  const catalogFilterPaginate = {
    duration_ms: round(filterMs),
    ...finalizeNet(filterNet),
    shell_preserved: filterCheck.shell_preserved,
  };
  const favToggle = {
    duration_ms: round(favMs),
    ...finalizeNet(favNet),
    state_flipped: true,
  };
  const confirmDialog = {
    duration_ms: round(confirmMs),
    focus_restored_on_escape: focusRestored,
    toast_shown: true,
    ...finalizeNet(confirmNet),
  };
  const navItem = {
    ...navItemTiming,
    has_chart_svg: hasChartSVG,
    ...finalizeNet(navItemNet),
    ...navItemCheck,
  };
  const clientControls = {
    duration_ms: round(clientMs),
    keyboard_tabs_ok: true,
    disclosure_ok: true,
    copy_ok: true,
    ...finalizeNet(clientNet),
  };
  const navSettings = {
    ...navSettingsTiming,
    ...finalizeNet(navSettingsNet),
    ...navSettingsCheck,
  };
  const settingsInvalid = {
    duration_ms: round(invalidMs),
    status: invalidResp.status(),
    pw_toggle_requests: pwToggleNet.requests,
    focus_moved_to_invalid: focusMovedToInvalid,
    ...finalizeNet(settingsInvalidNet),
  };
  const settingsValid = {
    duration_ms: round(validMs),
    ...finalizeNet(settingsValidNet),
  };

  const totalJourneyBytes =
    firstLoad.transfer_bytes +
    cmdPalette.transfer_bytes +
    navCatalog.transfer_bytes +
    catalogFilterPaginate.transfer_bytes +
    favToggle.transfer_bytes +
    confirmDialog.transfer_bytes +
    navItem.transfer_bytes +
    clientControls.transfer_bytes +
    navSettings.transfer_bytes +
    settingsInvalid.transfer_bytes +
    settingsValid.transfer_bytes;

  const totalJourneyRequests =
    firstLoad.requests +
    cmdPalette.requests +
    navCatalog.requests +
    catalogFilterPaginate.requests +
    favToggle.requests +
    confirmDialog.requests +
    navItem.requests +
    clientControls.requests +
    navSettings.requests +
    settingsInvalid.requests +
    settingsValid.requests;

  return {
    first_load: firstLoad,
    cmd_palette: cmdPalette,
    nav_catalog: navCatalog,
    catalog_filter_paginate: catalogFilterPaginate,
    favorite_toggle: favToggle,
    confirm_dialog: confirmDialog,
    nav_item: navItem,
    client_controls: clientControls,
    nav_settings: navSettings,
    settings_invalid: settingsInvalid,
    settings_valid: settingsValid,
    end_perf: endPerf,
    totals: {
      requests: totalJourneyRequests,
      transfer_bytes: totalJourneyBytes,
    },
  };
}

function summarizeIterations(runs) {
  function medObj(selector) {
    const items = runs.map(selector);
    const out = {};
    for (const key of Object.keys(items[0])) {
      if (key === "request_log") continue;
      const sample = items[0][key];
      if (typeof sample === "number") {
        out[key] = round(median(items.map((x) => x[key])));
      } else if (typeof sample === "boolean") {
        out[key] = items.every((x) => x[key] === true);
      } else {
        out[key] = sample;
      }
    }
    return out;
  }

  return {
    first_load: medObj((r) => r.first_load),
    cmd_palette: medObj((r) => r.cmd_palette),
    nav_catalog: medObj((r) => r.nav_catalog),
    catalog_filter_paginate: medObj((r) => r.catalog_filter_paginate),
    favorite_toggle: medObj((r) => r.favorite_toggle),
    confirm_dialog: medObj((r) => r.confirm_dialog),
    nav_item: medObj((r) => r.nav_item),
    client_controls: medObj((r) => r.client_controls),
    nav_settings: medObj((r) => r.nav_settings),
    settings_invalid: medObj((r) => r.settings_invalid),
    settings_valid: medObj((r) => r.settings_valid),
    end_perf: medObj((r) => r.end_perf),
    totals: medObj((r) => r.totals),
  };
}

async function main() {
  const args = parseArgs(process.argv);
  const base = args.base.replace(/\/+$/, "");
  const executablePath = findChromeExecutable();

  const browser = await chromium.launch({
    headless: true,
    executablePath,
    args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });

  try {
    // 1 unrecorded warmup iteration
    await runSingleIteration(browser, base, args.profile, args.stack);

    const iterations = [];
    for (let i = 0; i < args.runs; i++) {
      iterations.push(await runSingleIteration(browser, base, args.profile, args.stack));
    }

    const report = {
      stack: args.stack,
      profile: args.profile,
      base_url: base,
      runs: args.runs,
      browser_version: browser.version(),
      median: summarizeIterations(iterations),
      iterations,
    };

    const json = JSON.stringify(report, null, 2);
    if (args.out) {
      fs.mkdirSync(path.dirname(path.resolve(args.out)), { recursive: true });
      fs.writeFileSync(args.out, json + "\n");
    } else {
      console.log(json);
    }

    const m = report.median;
    console.log(
      `[${args.stack}/${args.profile}] first: ${m.first_load.transfer_bytes}B (js=${m.first_load.js_bytes}B, fcp=${m.first_load.fcp_ms}ms, script=${m.first_load.script_ms}ms, heap=${(m.first_load.js_heap_used_bytes / (1024 * 1024)).toFixed(1)}MiB) | ` +
        `journey: ${m.totals.transfer_bytes}B (${m.totals.requests}r) | a11y: escFocus=${m.confirm_dialog.focus_restored_on_escape} errFocus=${m.settings_invalid.focus_moved_to_invalid}`
    );
  } finally {
    await browser.close();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
