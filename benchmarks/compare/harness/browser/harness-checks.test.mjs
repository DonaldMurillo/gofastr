import test from "node:test";
import assert from "node:assert/strict";
import {
  waitForNetworkQuiet,
  matchesEndpoint,
  matchesCurrentBreadcrumb,
  collectVisibleToastTexts,
  hasNewVisibleToast,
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
