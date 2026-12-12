import fs from "node:fs";
import path from "node:path";
import { chromium } from "playwright-core";
import { waitForNetworkQuiet, matchesEndpoint, matchesCurrentBreadcrumb } from "./harness-checks.mjs";

function parseArgs(argv) {
  const args = {
    base: "http://127.0.0.1:18080",
    stack: "gofastr",
    runs: 5,
    out: "",
  };
  for (let i = 2; i < argv.length; i++) {
    const k = argv[i];
    const v = argv[i + 1];
    if (k === "--base") { args.base = v; i++; }
    else if (k === "--stack") { args.stack = v; i++; }
    else if (k === "--runs") { args.runs = Number.parseInt(v, 10) || 5; i++; }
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

async function runSingleIteration(browser, base) {
  await resetServer(base);

  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);

  await cdp.send("Network.enable");
  await cdp.send("DOM.enable");
  await cdp.send("CSS.enable");
  await cdp.send("Profiler.enable");

  const stylesheets = new Map();
  cdp.on("CSS.styleSheetAdded", (evt) => {
    stylesheets.set(evt.header.styleSheetId, {
      url: evt.header.sourceURL || "",
      length: evt.header.length || 0,
      isInline: Boolean(evt.header.isInline),
    });
  });

  const scripts = new Map();
  cdp.on("Debugger.scriptParsed", (evt) => {
    if (evt.url) scripts.set(evt.scriptId, evt.url);
  });

  const reqMeta = new Map();
  const reqStep = new Map();
  const inFlight = new Set();
  let lastActivityAt = Date.now();
  let stepNet = makeStepNet();
  function makeStepNet() {
    return { requests: 0, failed_requests: 0, transfer_bytes: 0, html_bytes: 0, css_bytes: 0, js_bytes: 0, other_bytes: 0 };
  }
  function startStepNet() {
    stepNet = makeStepNet();
    return stepNet;
  }

  cdp.on("Network.requestWillBeSent", (evt) => {
    const url = evt.request?.url || "";
    if (url.includes("/__bench/") || url.includes("/api/bench/") || url.includes("/__gofastr/sse")) return;
    if (evt.type === "EventSource" || evt.type === "WebSocket") return;
    lastActivityAt = Date.now();
    inFlight.add(evt.requestId);
    if (!reqStep.has(evt.requestId)) {
      stepNet.requests += 1;
      reqStep.set(evt.requestId, stepNet);
    }
  });

  cdp.on("Network.responseReceived", (evt) => {
    if (evt.response.url.includes("/__bench/") || evt.response.url.includes("/api/bench/")) return;
    if (reqStep.has(evt.requestId)) {
      lastActivityAt = Date.now();
    }
    reqMeta.set(evt.requestId, {
      url: evt.response.url,
      mime: evt.response.mimeType,
      fromDiskCache: evt.response.fromDiskCache,
      status: evt.response.status,
    });
  });

  cdp.on("Network.loadingFinished", (evt) => {
    const hadInFlight = inFlight.delete(evt.requestId);
    const targetNet = reqStep.get(evt.requestId);
    const meta = reqMeta.get(evt.requestId);
    reqStep.delete(evt.requestId);
    reqMeta.delete(evt.requestId);
    if (hadInFlight || targetNet) {
      lastActivityAt = Date.now();
    }
    if (!targetNet || !meta) return;
    const bytes = Math.max(0, evt.encodedDataLength || 0);
    targetNet.transfer_bytes += bytes;
    const kind = classifyAsset(meta.mime, meta.url);
    targetNet[`${kind}_bytes`] += bytes;
  });

  cdp.on("Network.loadingFailed", (evt) => {
    const hadInFlight = inFlight.delete(evt.requestId);
    const targetNet = reqStep.get(evt.requestId);
    reqStep.delete(evt.requestId);
    reqMeta.delete(evt.requestId);
    if (hadInFlight || targetNet) {
      lastActivityAt = Date.now();
    }
    if (targetNet) {
      targetNet.failed_requests += 1;
    }
  });

  async function settle() {
    await waitForNetworkQuiet({
      getInFlight: () => inFlight.size,
      getLastActivityAt: () => lastActivityAt,
      sleep: (ms) => page.waitForTimeout(ms),
      quietMs: 120,
      maxMs: 3000,
      url: page.url(),
    });
  }

  // --- Step 1: First load (/) ---
  await cdp.send("CSS.startRuleUsageTracking");
  await cdp.send("Profiler.startPreciseCoverage", { callCount: false, detailed: true });

  const firstLoadNet = startStepNet();
  const t0 = performance.now();
  await page.goto(`${base}/`, { waitUntil: "load" });
  await settle();
  const firstLoadWallMs = performance.now() - t0;

  const navPerf = await page.evaluate(() => {
    const nav = performance.getEntriesByType("navigation")[0];
    const paints = performance.getEntriesByType("paint");
    const fcp = paints.find((p) => p.name === "first-contentful-paint");
    window.__benchHeaderRef = document.querySelector("[data-bench-header]");
    return {
      ttfb_ms: nav ? nav.responseStart : 0,
      dom_content_loaded_ms: nav ? nav.domContentLoadedEventEnd : 0,
      load_ms: nav ? nav.loadEventEnd : 0,
      fcp_ms: fcp ? fcp.startTime : 0,
    };
  });

  // Measure CSS rule coverage on /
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
      // fallback to header length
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

  // Measure JS coverage on / (V8 detailed coverage: innermost range determines executed vs unused)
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
    css_total_bytes: cssTotalBytes,
    css_used_bytes: cssUsedBytes,
    css_unused_pct: cssTotalBytes > 0 ? round(((cssTotalBytes - cssUsedBytes) / cssTotalBytes) * 100) : 0,
    js_total_bytes: jsTotalBytes,
    js_used_bytes: jsUsedBytes,
    js_unused_pct: jsTotalBytes > 0 ? round(((jsTotalBytes - jsUsedBytes) / jsTotalBytes) * 100) : 0,
  };

  async function waitUntil(fn, timeoutMs = 15000) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      if (await fn()) return;
      await page.waitForTimeout(25);
    }
    throw new Error(`waitUntil timed out after ${timeoutMs}ms (url=${page.url()})`);
  }

  async function markShell() {
    await page.evaluate(() => {
      window.__benchHeaderRef = document.querySelector("[data-bench-header]");
    });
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

  // --- Step 2: Navigate / -> /catalog ---
  await markShell();
  const navCatalogNet = startStepNet();
  const tNavCatalog = performance.now();
  await page.click('nav[data-bench-nav] a[href="/catalog"]');
  await page.waitForSelector("[data-bench-table]");
  await settle();
  const navCatalogMs = performance.now() - tNavCatalog;
  const navCatalogCheck = await checkShellAndCrumbs("Catalog");
  if (!navCatalogCheck.shell_preserved) {
    throw new Error("navigation to /catalog did not preserve <header> shell");
  }
  if (!navCatalogCheck.crumbs_updated) {
    throw new Error(`navigation to /catalog did not update breadcrumbs to Catalog (got ${JSON.stringify(navCatalogCheck.crumbs_text)})`);
  }

  // --- Step 3: Filter & Paginate on /catalog ---
  await markShell();
  const filterNet = startStepNet();
  const tFilter = performance.now();
  await page.fill('[data-bench-filter-form] input[name="q"]', "alpha");
  await page.click('[data-bench-filter-form] button[type="submit"]');
  await waitUntil(async () => {
    const t = (await page.locator("[data-bench-table]").textContent()) || "";
    return t.includes("Alpha") && !t.includes("Beta Service");
  });
  await settle();
  await page.click('[data-bench-pagination] a[href*="page=2"]');
  await waitUntil(async () => page.url().includes("page=2"));
  await settle();
  const filterMs = performance.now() - tFilter;
  const filterCheck = await checkShellAndCrumbs("Catalog");
  if (!filterCheck.shell_preserved) {
    throw new Error("catalog filter/pagination did not preserve <header> shell");
  }
  if (!filterCheck.crumbs_updated) {
    throw new Error(`catalog filter/pagination lost Catalog breadcrumb (got ${JSON.stringify(filterCheck.crumbs_text)})`);
  }

  // --- Step 4: Interactive favorite toggle (both star and unstar round-trip) ---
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
    const cur = await page.locator(`[data-bench-fav="${favId}"]`).first().getAttribute("aria-pressed");
    return cur === wantPressed;
  });
  await settle();
  const favMs = performance.now() - tFav;

  // Verify reverse direction (untoggle) in its own network bucket so favNet matches favMs 1:1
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
    const cur = await page.locator(`[data-bench-fav="${favId}"]`).first().getAttribute("aria-pressed");
    return cur === beforePressed;
  });
  await settle();
  if (unfavVerifyNet.requests < 1 || unfavVerifyNet.failed_requests > 0) {
    throw new Error(`favorite untoggle network verification failed: ${JSON.stringify(unfavVerifyNet)}`);
  }

  // --- Step 5: Navigate /catalog -> /items/{id} + client tabs & disclosure ---
  await markShell();
  const firstItemLink = page.locator("[data-bench-item-link]").first();
  const expectedItemName = ((await firstItemLink.textContent()) || "").trim();
  const expectedItemHref = (await firstItemLink.getAttribute("href")) || "";
  const expectedItemId = expectedItemHref.split("/").filter(Boolean).pop() || "";
  const navItemNet = startStepNet();
  const tNavItem = performance.now();
  await firstItemLink.click();
  await page.waitForSelector("[data-bench-tabs]");
  await settle();
  const navItemMs = performance.now() - tNavItem;
  const navItemCheck = await checkShellAndCrumbs([expectedItemName, expectedItemId ? `Item #${expectedItemId}` : ""]);
  if (!navItemCheck.shell_preserved) {
    throw new Error("navigation to /items/{id} did not preserve <header> shell");
  }
  if (!navItemCheck.crumbs_updated) {
    throw new Error(
      `navigation to /items/${expectedItemId} did not update breadcrumbs to item ${JSON.stringify(expectedItemName)} (got ${JSON.stringify(navItemCheck.crumbs_text)})`
    );
  }

  // Client-only interactions (tabs + disclosure)
  const clientNet = startStepNet();
  const tClient = performance.now();
  const secondTab = page.locator('[data-bench-tabs] [role="tab"]').nth(1);
  await secondTab.click();
  await waitUntil(async () => (await secondTab.getAttribute("aria-selected")) === "true");
  await page.click("[data-bench-disclosure] summary");
  await waitUntil(async () => (await page.locator("[data-bench-disclosure]").getAttribute("open")) !== null);
  await settle();
  if (clientNet.requests !== 0) {
    throw new Error(`client-only controls (tabs/disclosure) triggered ${clientNet.requests} network requests, want 0`);
  }
  const clientMs = performance.now() - tClient;

  // --- Step 6: Navigate -> /settings + validation error + valid save ---
  await markShell();
  const navSettingsNet = startStepNet();
  const tNavSettings = performance.now();
  await page.click('nav[data-bench-nav] a[href="/settings"]');
  await page.waitForSelector("[data-bench-form]");
  await settle();
  const navSettingsMs = performance.now() - tNavSettings;
  const navSettingsCheck = await checkShellAndCrumbs("Settings");
  if (!navSettingsCheck.shell_preserved) {
    throw new Error("navigation to /settings did not preserve <header> shell");
  }
  if (!navSettingsCheck.crumbs_updated) {
    throw new Error(`navigation to /settings did not update breadcrumbs to Settings (got ${JSON.stringify(navSettingsCheck.crumbs_text)})`);
  }

  // Invalid submit -> verify HTTP 400 + validation error markup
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
    const count = await page.locator('[data-bench-form-error], [data-hui-field-error]:not(:empty), [aria-invalid="true"]').count();
    return count > 0;
  });
  await settle();
  const invalidMs = performance.now() - tInvalid;

  // Valid submit -> verify HTTP 2xx + confirmation status
  const settingsValidNet = startStepNet();
  await page.fill('[data-bench-input="workspace_name"]', "PulseBench Verified");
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
  await settle();
  const validMs = performance.now() - tValid;

  await context.close();

  const firstLoad = { ...firstLoadBase, ...firstLoadNet };
  const navCatalog = { duration_ms: round(navCatalogMs), ...navCatalogNet, ...navCatalogCheck };
  const catalogFilterPaginate = { duration_ms: round(filterMs), ...filterNet, shell_preserved: filterCheck.shell_preserved };
  const favToggle = { duration_ms: round(favMs), ...favNet, state_flipped: true };
  const navItem = { duration_ms: round(navItemMs), ...navItemNet, ...navItemCheck };
  const clientControls = { duration_ms: round(clientMs), ...clientNet };
  const navSettings = { duration_ms: round(navSettingsMs), ...navSettingsNet, ...navSettingsCheck };
  const settingsInvalid = { duration_ms: round(invalidMs), ...settingsInvalidNet };
  const settingsValid = { duration_ms: round(validMs), ...settingsValidNet };

  const totalJourneyBytes =
    firstLoad.transfer_bytes +
    navCatalog.transfer_bytes +
    catalogFilterPaginate.transfer_bytes +
    favToggle.transfer_bytes +
    navItem.transfer_bytes +
    clientControls.transfer_bytes +
    navSettings.transfer_bytes +
    settingsInvalid.transfer_bytes +
    settingsValid.transfer_bytes;

  const totalJourneyRequests =
    firstLoad.requests +
    navCatalog.requests +
    catalogFilterPaginate.requests +
    favToggle.requests +
    navItem.requests +
    clientControls.requests +
    navSettings.requests +
    settingsInvalid.requests +
    settingsValid.requests;

  return {
    first_load: firstLoad,
    nav_catalog: navCatalog,
    catalog_filter_paginate: catalogFilterPaginate,
    favorite_toggle: favToggle,
    nav_item: navItem,
    client_controls: clientControls,
    nav_settings: navSettings,
    settings_invalid: settingsInvalid,
    settings_valid: settingsValid,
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
    nav_catalog: medObj((r) => r.nav_catalog),
    catalog_filter_paginate: medObj((r) => r.catalog_filter_paginate),
    favorite_toggle: medObj((r) => r.favorite_toggle),
    nav_item: medObj((r) => r.nav_item),
    client_controls: medObj((r) => r.client_controls),
    nav_settings: medObj((r) => r.nav_settings),
    settings_invalid: medObj((r) => r.settings_invalid),
    settings_valid: medObj((r) => r.settings_valid),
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
    // 1 warmup iteration (unrecorded) to ensure JIT/caches settle identically across stacks
    await runSingleIteration(browser, base);

    const iterations = [];
    for (let i = 0; i < args.runs; i++) {
      const res = await runSingleIteration(browser, base);
      iterations.push(res);
    }

    const report = {
      stack: args.stack,
      base_url: base,
      runs: args.runs,
      browser_version: browser.version(),
      median: summarizeIterations(iterations),
      iterations,
    };

    const json = JSON.stringify(report, null, 2);
    if (args.out) {
      fs.mkdirSync(path.dirname(path.resolve(args.out)), { recursive: true });
      fs.writeFileSync(args.out, json);
    } else {
      console.log(json);
    }

    const m = report.median;
    console.log(
      `[${args.stack}] first_load: ${m.first_load.transfer_bytes}B (${m.first_load.requests} reqs, css=${m.first_load.css_bytes}B, js=${m.first_load.js_bytes}B, unusedCSS=${m.first_load.css_unused_pct}%) | ` +
        `nav->catalog: ${m.nav_catalog.transfer_bytes}B (${m.nav_catalog.duration_ms}ms, shell=${m.nav_catalog.shell_preserved}) | ` +
        `journey total: ${m.totals.transfer_bytes}B (${m.totals.requests} reqs)`
    );
  } finally {
    await browser.close();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
