import test from "node:test";
import assert from "node:assert/strict";
import {
  waitForNetworkQuiet,
  matchesEndpoint,
  matchesCurrentBreadcrumb,
  collectVisibleToastTexts,
  hasNewVisibleToast,
  computePostFCPTBT,
  verifyCatalogPostArchiveState,
  selectReportStacks,
  isIgnorableBenchmarkUrl,
  classifyNavRequestPhase,
  summarizeStepRequests,
} from "./harness-checks.mjs";
import * as bareNextValidation from "../../apps/nextjs/src/lib/validation.ts";
import * as fullNextValidation from "../../full-ui/apps/nextjs/src/lib/validation.ts";
import * as fullAstroValidation from "../../full-ui/apps/astro/src/lib/validation.ts";
import * as dbNextValidation from "../../db-ssr/apps/nextjs/lib/validation.mjs";
import * as dbAstroValidation from "../../db-ssr/apps/astro/src/lib/validation.mjs";

test("waitForNetworkQuiet rejects inherited prior quiet time and waits full fresh window", async () => {
  let clock = 5000;
  let inFlight = 0;
  let lastActivityAt = 1000; // quiet for 4000ms before settle started
  const sleeps = [];
  await waitForNetworkQuiet({
    getInFlight: () => inFlight,
    getLastActivityAt: () => lastActivityAt,
    now: () => clock,
    sleep: async (ms) => {
      sleeps.push(ms);
      clock += ms;
    },
    quietMs: 120,
    maxMs: 3000,
    url: "http://127.0.0.1:18080/",
  });
  assert.ok(clock - 5000 >= 120, `expected >=120ms fresh quiet observation, got ${clock - 5000}ms`);
  assert.ok(sleeps.length > 0, "must not return immediately on inherited quiet time");
});

test("waitForNetworkQuiet rejects quiet window that finishes after deadline (2890ms -> 3016ms)", async () => {
  let clock = 0;
  let inFlight = 1;
  let lastActivityAt = 0;
  await assert.rejects(
    () =>
      waitForNetworkQuiet({
        getInFlight: () => inFlight,
        getLastActivityAt: () => lastActivityAt,
        now: () => clock,
        sleep: async (ms) => {
          clock += ms;
          if (clock >= 2890 && inFlight > 0) {
            inFlight = 0;
            lastActivityAt = 2890;
          }
        },
        quietMs: 120,
        maxMs: 3000,
        url: "http://127.0.0.1:18080/catalog",
      }),
    /network did not stay quiet/
  );
});

test("waitForNetworkQuiet catches short request starting and ending between polls", async () => {
  let clock = 0;
  let inFlight = 0;
  let lastActivityAt = 0;
  let firedBetweenPolls = false;
  await waitForNetworkQuiet({
    getInFlight: () => inFlight,
    getLastActivityAt: () => lastActivityAt,
    now: () => clock,
    sleep: async (ms) => {
      clock += ms;
      if (!firedBetweenPolls && clock === 75) {
        firedBetweenPolls = true;
        // Request started at 60ms and ended at 70ms (inFlight is already 0 at poll time)
        lastActivityAt = 70;
      }
    },
    quietMs: 120,
    maxMs: 3000,
  });
  assert.ok(clock >= 190, `expected quiet window to restart from 70ms -> >=190ms, got ${clock}ms`);
});

test("matchesEndpoint enforces exact origin, pathname, and HTTP method", () => {
  const base = "http://127.0.0.1:18080";
  assert.equal(matchesEndpoint(`${base}/api/settings`, "POST", base, "/api/settings", "POST"), true);
  assert.equal(matchesEndpoint(`${base}/api/settings?x=1`, "POST", base, "/api/settings", "POST"), true);
  assert.equal(matchesEndpoint(`${base}/api/settings/analytics`, "POST", base, "/api/settings", "POST"), false);
  assert.equal(matchesEndpoint(`${base}/telemetry?ref=/api/settings`, "POST", base, "/api/settings", "POST"), false);
  assert.equal(matchesEndpoint("http://other.example/api/settings", "POST", base, "/api/settings", "POST"), false);
  assert.equal(matchesEndpoint(`${base}/api/settings`, "GET", base, "/api/settings", "POST"), false);
  assert.equal(matchesEndpoint(`${base}/api/items/42/archive`, "POST", base, "/api/items/42/archive", "POST"), true);
  assert.equal(matchesEndpoint(`${base}/api/items/42/archive/extra`, "POST", base, "/api/items/42/archive", "POST"), false);
});

test("matchesCurrentBreadcrumb requires single aria-current=page and exact label", () => {
  assert.equal(matchesCurrentBreadcrumb(["Item #42"], ["Alpha 042", "Item #42"]).ok, true);
  assert.equal(matchesCurrentBreadcrumb(["  Item   #42  "], ["Item #42"]).ok, true);
  // Rejects substring match (Item #420 must NOT match Item #42)
  assert.equal(matchesCurrentBreadcrumb(["Item #420"], ["Item #42"]).ok, false);
  // Rejects missing or duplicate aria-current="page"
  assert.equal(matchesCurrentBreadcrumb([], ["Item #42"]).ok, false);
  assert.equal(matchesCurrentBreadcrumb(["Catalog", "Item #42"], ["Item #42"]).ok, false);
});

test("collectVisibleToastTexts rejects opacity:0 ancestors and ignores hidden descendants", () => {
  const visibleBox = { hidden: false, display: "block", visibility: "visible", opacity: "1" };
  const hiddenOpacityAncestor = { hidden: false, display: "block", visibility: "visible", opacity: "0" };
  const hiddenDisplayDesc = { hidden: false, display: "none", visibility: "visible", opacity: "1" };
  const hiddenOpacityDesc = { hidden: false, display: "inline", visibility: "visible", opacity: "0" };

  // Toast with opacity:0 ancestor must be excluded even though toast itself has opacity:1
  const fadedAncestorToast = {
    width: 240,
    height: 48,
    ancestors: [visibleBox, hiddenOpacityAncestor, visibleBox],
    tree: {
      type: "element",
      ...visibleBox,
      children: [{ type: "text", text: "Settings saved" }],
    },
  };
  assert.deepEqual(collectVisibleToastTexts([fadedAncestorToast]), []);

  // Visible toast whose only matching text is inside display:none or opacity:0 descendants must not leak hidden text
  const hiddenChildToast = {
    width: 240,
    height: 48,
    ancestors: [visibleBox, visibleBox],
    tree: {
      type: "element",
      ...visibleBox,
      children: [
        { type: "element", ...hiddenDisplayDesc, children: [{ type: "text", text: "Settings saved" }] },
        { type: "element", ...hiddenOpacityDesc, children: [{ type: "text", text: "Service archived" }] },
      ],
    },
  };
  assert.deepEqual(collectVisibleToastTexts([hiddenChildToast]), []);

  // Truly visible toast with nested visible span + ignored hidden sibling passes with only visible text
  const mixedVisibleToast = {
    width: 240,
    height: 48,
    ancestors: [visibleBox, visibleBox],
    tree: {
      type: "element",
      ...visibleBox,
      children: [
        { type: "element", ...visibleBox, children: [{ type: "text", text: "Service archived" }] },
        { type: "element", ...hiddenDisplayDesc, children: [{ type: "text", text: "hidden detail" }] },
      ],
    },
  };
  assert.deepEqual(collectVisibleToastTexts([mixedVisibleToast]), ["Service archived"]);
});

test("hasNewVisibleToast rejects stale or hidden toasts and accepts newly visible ones", () => {
  // Stale toast already visible before action
  assert.equal(hasNewVisibleToast(["Settings saved"], ["Settings saved"], "settings saved"), false);
  // Hidden toast is not in visibleTexts
  assert.equal(hasNewVisibleToast([], [], "settings saved"), false);
  // Newly appeared visible toast passes
  assert.equal(hasNewVisibleToast([], ["Settings saved"], "settings saved"), true);
  assert.equal(hasNewVisibleToast(["Settings saved"], ["Settings saved", "Settings saved"], "settings saved"), true);
});

test("production JS/TS validation modules enforce linear Unicode trim, strict IDs, and repeated query params", () => {
  const settingsModules = [
    ["apps/nextjs", bareNextValidation],
    ["full-ui/apps/nextjs", fullNextValidation],
    ["full-ui/apps/astro", fullAstroValidation],
  ];
  for (const [label, mod] of settingsModules) {
    assert.equal(mod.trimSettingsField("\uFEFFab"), "ab", `${label}: BOM trim`);
    assert.equal(mod.trimSettingsField("\u0085ab"), "ab", `${label}: NEL trim`);
    assert.equal(mod.trimSettingsField("\uFEFFééé\u0085"), "ééé", `${label}: Unicode trim`);
    assert.equal(Array.from(mod.trimSettingsField("éé")).length, 2, `${label}: 2-rune count`);
    assert.equal(Array.from(mod.trimSettingsField("ééé")).length, 3, `${label}: 3-rune count`);

    const pathological = "a" + " ".repeat(100000) + "b";
    const t0 = performance.now();
    const out = mod.trimSettingsField(pathological);
    const elapsed = performance.now() - t0;
    assert.equal(out.length, pathological.length, `${label}: pathological length`);
    assert.ok(elapsed < 50, `${label}: trimSettingsField took ${elapsed}ms, expected linear time`);
  }

  const allModules = [
    ...settingsModules,
    ["db-ssr/apps/nextjs", dbNextValidation],
    ["db-ssr/apps/astro", dbAstroValidation],
  ];
  for (const [label, mod] of allModules) {
    assert.equal(mod.parsePositiveIntId("42"), 42, `${label}: valid id`);
    assert.equal(mod.parsePositiveIntId("1"), 1, `${label}: min id`);
    for (const bad of ["42abc", "0", "-1", "01", " 42", "42 ", "1e2", "99999999999999999999", "", undefined]) {
      assert.equal(mod.parsePositiveIntId(bad), null, `${label}: reject ${JSON.stringify(bad)}`);
    }

    assert.equal(mod.firstQueryParam("alpha"), "alpha", `${label}: single param`);
    assert.equal(mod.firstQueryParam(["alpha", "beta"]), "alpha", `${label}: repeated param picks first`);
    assert.equal(mod.firstQueryParam([]), "", `${label}: empty array param`);
    assert.equal(mod.firstQueryParam(undefined), "", `${label}: missing param`);
  }
});

test("parseSettingsRequest rejects File uploads, malformed forms, and unsupported media types", async () => {
  const settingsModules = [
    ["apps/nextjs", bareNextValidation, ["workspace_name", "region", "alerts_email"]],
    ["full-ui/apps/nextjs", fullNextValidation, ["workspace_name", "region", "alerts_email", "api_key", "maintenance_date"]],
    ["full-ui/apps/astro", fullAstroValidation, ["workspace_name", "region", "alerts_email", "api_key", "maintenance_date"]],
  ];
  for (const [label, mod, fields] of settingsModules) {
    // Uploaded File as workspace_name must be rejected with 400 (never stored as "[object File]")
    const fd = new FormData();
    fd.set("workspace_name", new File(["hello"], "name.txt", { type: "text/plain" }));
    const fileRes = await mod.parseSettingsRequest(new Request("http://127.0.0.1/api/settings", { method: "POST", body: fd }), fields);
    assert.equal(fileRes.ok, false, `${label}: File upload must fail`);
    assert.equal(fileRes.status, 400, `${label}: File upload status`);

    // Duplicate multipart field: string followed by File under same key must still fail with 400
    const dupFd = new FormData();
    dupFd.append("workspace_name", "Active");
    dupFd.append("workspace_name", new File(["hello"], "name.txt", { type: "text/plain" }));
    const dupFileRes = await mod.parseSettingsRequest(
      new Request("http://127.0.0.1/api/settings", { method: "POST", body: dupFd }),
      fields
    );
    assert.equal(dupFileRes.ok, false, `${label}: duplicate multipart File must fail`);
    assert.equal(dupFileRes.status, 400, `${label}: duplicate multipart File status`);

    // Malformed percent-encoding in urlencoded form -> 400
    const badPctRes = await mod.parseSettingsRequest(
      new Request("http://127.0.0.1/api/settings", {
        method: "POST",
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
        body: "workspace_name=Saved&region=%ZZ",
      }),
      fields
    );
    assert.equal(badPctRes.ok, false, `${label}: malformed %ZZ form must fail`);
    assert.equal(badPctRes.status, 400, `${label}: malformed %ZZ form status`);

    // Valid urlencoded form -> accepted
    const validFormRes = await mod.parseSettingsRequest(
      new Request("http://127.0.0.1/api/settings", {
        method: "POST",
        headers: { "Content-Type": "application/x-www-form-urlencoded; charset=utf-8" },
        body: "workspace_name=Pulse+Bench%20OK&region=eu-west",
      }),
      fields
    );
    assert.equal(validFormRes.ok, true, `${label}: valid urlencoded form accepted`);
    assert.equal(validFormRes.values.workspace_name, "Pulse Bench OK", `${label}: decoded urlencoded value`);

    // Unsupported media type text/plain -> 415
    const plainRes = await mod.parseSettingsRequest(
      new Request("http://127.0.0.1/api/settings", {
        method: "POST",
        headers: { "Content-Type": "text/plain" },
        body: "workspace_name=Test",
      }),
      fields
    );
    assert.equal(plainRes.ok, false, `${label}: text/plain must fail`);
    assert.equal(plainRes.status, 415, `${label}: text/plain status`);

    // Malformed multipart without boundary -> 400 (never throws TypeError)
    const badMultipartRes = await mod.parseSettingsRequest(
      new Request("http://127.0.0.1/api/settings", {
        method: "POST",
        headers: { "Content-Type": "multipart/form-data" },
        body: "not-multipart",
      }),
      fields
    );
    assert.equal(badMultipartRes.ok, false, `${label}: malformed multipart must fail`);
    assert.equal(badMultipartRes.status, 400, `${label}: malformed multipart status`);

    // Mixed-case Application/JSON -> accepted
    const mixedCaseJson = await mod.parseSettingsRequest(
      new Request("http://127.0.0.1/api/settings", {
        method: "POST",
        headers: { "Content-Type": "Application/JSON; charset=utf-8" },
        body: JSON.stringify({ workspace_name: "PulseBench" }),
      }),
      fields
    );
    assert.equal(mixedCaseJson.ok, true, `${label}: mixed-case JSON accepted`);
    assert.equal(mixedCaseJson.values.workspace_name, "PulseBench", `${label}: JSON field value`);
  }
});

test("computePostFCPTBT excludes pre-FCP long tasks and clips straddling tasks", () => {
  // 150ms task ending at 170ms before FCP at 200ms contributes 0ms to TBT
  assert.deepEqual(
    computePostFCPTBT([{ startTime: 20, duration: 150 }], 200),
    { tbt_ms: 0, long_tasks: 0 }
  );
  // 150ms task starting after FCP contributes 100ms
  assert.deepEqual(
    computePostFCPTBT([{ startTime: 250, duration: 150 }], 200),
    { tbt_ms: 100, long_tasks: 1 }
  );
  // Task straddling FCP (150ms..280ms -> 80ms post-FCP) contributes 30ms
  assert.deepEqual(
    computePostFCPTBT([{ startTime: 150, duration: 130 }], 200),
    { tbt_ms: 30, long_tasks: 1 }
  );
});

test("verifyCatalogPostArchiveState rejects unfiltered table HTML and verifies exact surviving IDs", () => {
  const page2Alpha = Array.from({ length: 20 }, (_, i) => String(101 + i * 5));
  const expectedRemaining = page2Alpha.slice(1); // 106..196 by 5
  const unfilteredPage1 = Array.from({ length: 20 }, (_, i) => String(i + 1));

  // Unfiltered table HTML while URL still says q=alpha&page=2 must fail
  assert.equal(
    verifyCatalogPostArchiveState({
      beforeIds: page2Alpha,
      afterIds: unfilteredPage1,
      archivedId: "101",
      filterValue: "alpha",
      activePageText: "2",
      wantQuery: "alpha",
      wantPage: 2,
    }).ok,
    false
  );

  // Wrong active page must fail
  assert.equal(
    verifyCatalogPostArchiveState({
      beforeIds: page2Alpha,
      afterIds: expectedRemaining,
      archivedId: "101",
      filterValue: "alpha",
      activePageText: "1",
      wantQuery: "alpha",
      wantPage: 2,
    }).ok,
    false
  );

  // Exact remaining rows + preserved filter + page 2 passes
  assert.equal(
    verifyCatalogPostArchiveState({
      beforeIds: page2Alpha,
      afterIds: expectedRemaining,
      archivedId: "101",
      filterValue: "alpha",
      activePageText: "2",
      wantQuery: "alpha",
      wantPage: 2,
    }).ok,
    true
  );
});

test("db-ssr JS addComment returns null for nonexistent article without inserting comments", async () => {
  process.env.DB_PATH = ":memory:";
  const nextDb = await import("../../db-ssr/apps/nextjs/lib/db.mjs");
  const astroDb = await import("../../db-ssr/apps/astro/src/lib/db.mjs");
  for (const [label, dbMod] of [
    ["db-ssr/nextjs", nextDb],
    ["db-ssr/astro", astroDb],
  ]) {
    assert.equal(dbMod.addComment(501, "Ada", "Missing article"), null, `${label}: missing article returns null`);
    const existing = dbMod.getArticle(42);
    assert.ok(existing, `${label}: seeded article 42 exists`);
    const beforeCount = existing.comments.length;
    const cid = dbMod.addComment(42, "Ada", "Valid comment");
    assert.ok(typeof cid === "number" && cid > 1500, `${label}: valid comment returns new id`);
    assert.equal(dbMod.getArticle(42).comments.length, beforeCount + 1, `${label}: comment persisted for article 42`);
  }
});

test("selectReportStacks honors run manifest stacks and excludes stale unmentioned captures", () => {
  const allowed = ["gofastr", "htmx", "nextjs", "astro"];
  const allPresent = () => true;
  // Reused directory with stale htmx/nextjs/astro files but env.json from a GoFastr-only run
  assert.deepEqual(
    selectReportStacks({ git_sha: "abc1234", stacks: ["gofastr"] }, allowed, allPresent),
    ["gofastr"]
  );
  // Legacy env.json without stacks falls back to artifact discovery
  assert.deepEqual(
    selectReportStacks({ git_sha: "old1234" }, allowed, (s) => s === "gofastr" || s === "htmx"),
    ["gofastr", "htmx"]
  );
});

test("isIgnorableBenchmarkUrl excludes data:/blob: URIs and bench/SSE telemetry endpoints", () => {
  assert.equal(isIgnorableBenchmarkUrl(""), true);
  assert.equal(isIgnorableBenchmarkUrl("data:image/svg+xml,%3Csvg/%3E"), true);
  assert.equal(isIgnorableBenchmarkUrl("blob:http://127.0.0.1:18080/abc"), true);
  assert.equal(isIgnorableBenchmarkUrl("http://127.0.0.1:18080/__bench/reset"), true);
  assert.equal(isIgnorableBenchmarkUrl("http://127.0.0.1:18080/__gofastr/sse?s=1"), true);
  assert.equal(isIgnorableBenchmarkUrl("http://127.0.0.1:18080/catalog"), false);
  assert.equal(isIgnorableBenchmarkUrl("http://127.0.0.1:18080/__gofastr/comp/ui-data-table.css"), false);
});

test("summarizeStepRequests classifies requests by painted and behaviours milestones", () => {
  const log = [
    { url: "/catalog", kind: "html", start_ms: 2, end_ms: 180 },
    { url: "/__gofastr/comp/ui-data-table.css", kind: "css", start_ms: 182, end_ms: 340 },
    { url: "/__gofastr/runtime/rpc.js", kind: "js", start_ms: 355, end_ms: 520 },
    { url: "/__gofastr/widgets?page=%2Fcatalog", kind: "other", start_ms: 600, end_ms: 750 },
  ];
  const summary = summarizeStepRequests(log, 350, 540);
  assert.deepEqual(summary, {
    before_paint_reqs: 2,
    before_behaviours_reqs: 1,
    after_behaviours_reqs: 1,
    html_reqs: 1,
    css_reqs: 1,
    js_reqs: 1,
    other_reqs: 1,
  });
  assert.deepEqual(
    log.map((r) => r.phase),
    ["before_paint", "before_paint", "before_behaviours", "after_behaviours"]
  );
});
