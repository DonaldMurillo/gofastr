import test from "node:test";
import assert from "node:assert/strict";
import {
  waitForNetworkQuiet,
  matchesCurrentBreadcrumb,
  hasNewVisibleToast,
  trimSettingsField,
} from "./harness-checks.mjs";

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

test("matchesCurrentBreadcrumb requires single aria-current=page and exact label", () => {
  assert.equal(matchesCurrentBreadcrumb(["Item #42"], ["Alpha 042", "Item #42"]).ok, true);
  assert.equal(matchesCurrentBreadcrumb(["  Item   #42  "], ["Item #42"]).ok, true);
  // Rejects substring match (Item #420 must NOT match Item #42)
  assert.equal(matchesCurrentBreadcrumb(["Item #420"], ["Item #42"]).ok, false);
  // Rejects missing or duplicate aria-current="page"
  assert.equal(matchesCurrentBreadcrumb([], ["Item #42"]).ok, false);
  assert.equal(matchesCurrentBreadcrumb(["Catalog", "Item #42"], ["Item #42"]).ok, false);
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

test("trimSettingsField matches Go Unicode whitespace/BOM/NEL contract in linear time", () => {
  assert.equal(trimSettingsField("\uFEFFab"), "ab");
  assert.equal(trimSettingsField("\u0085ab"), "ab");
  assert.equal(trimSettingsField("\uFEFFééé\u0085"), "ééé");
  assert.equal(Array.from(trimSettingsField("éé")).length, 2);
  assert.equal(Array.from(trimSettingsField("ééé")).length, 3);

  // Linear worst-case check: 100k interior spaces followed by non-space must finish instantly
  const pathological = "a" + " ".repeat(100000) + "b";
  const t0 = performance.now();
  const out = trimSettingsField(pathological);
  const elapsed = performance.now() - t0;
  assert.equal(out.length, pathological.length);
  assert.ok(elapsed < 50, `trimSettingsField took ${elapsed}ms, expected linear time`);
});
