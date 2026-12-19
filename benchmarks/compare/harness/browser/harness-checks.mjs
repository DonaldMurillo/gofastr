// Shared deterministic verification helpers for PulseBench browser harnesses.

export async function waitForNetworkQuiet({
  getInFlight,
  getLastActivityAt,
  now = () => Date.now(),
  sleep,
  quietMs = 120,
  maxMs = 3000,
  url = "",
}) {
  const startedAt = now();
  const deadline = startedAt + maxMs;
  while (true) {
    const t = now();
    const quietStart = Math.max(startedAt, getLastActivityAt());
    if (getInFlight() === 0 && t - quietStart >= quietMs && t <= deadline) {
      return;
    }
    if (t >= deadline) {
      throw new Error(
        `network did not stay quiet for ${quietMs}ms within ${maxMs}ms (inFlight=${getInFlight()}, quiet=${Math.max(0, t - quietStart)}ms on ${url})`
      );
    }
    await sleep(Math.min(25, Math.max(1, deadline - t)));
  }
}

export function normalizeText(s) {
  return String(s || "").trim().replace(/\s+/g, " ");
}

export function matchesEndpoint(urlStr, method, base, expectedPathname, expectedMethod) {
  if (String(method || "").toUpperCase() !== String(expectedMethod || "").toUpperCase()) {
    return false;
  }
  try {
    const u = new URL(urlStr);
    const b = new URL(base);
    return u.origin === b.origin && u.pathname === expectedPathname;
  } catch {
    return false;
  }
}

export function matchesCurrentBreadcrumb(currentTexts, expectedLabels) {
  const list = Array.isArray(currentTexts) ? currentTexts : [];
  if (list.length !== 1) {
    return { ok: false, text: list.map(normalizeText).join(" | ") };
  }
  const actual = normalizeText(list[0]);
  const wants = (Array.isArray(expectedLabels) ? expectedLabels : [expectedLabels])
    .map(normalizeText)
    .filter(Boolean);
  return { ok: wants.some((w) => actual === w), text: actual };
}

export function isBoxVisible(box) {
  if (!box || box.hidden) return false;
  if (box.display === "none" || box.visibility === "hidden" || box.visibility === "collapse") {
    return false;
  }
  const opacity = Number.parseFloat(String(box.opacity ?? "1"));
  return Number.isFinite(opacity) && opacity > 0;
}

export function extractVisibleSnapshotText(node) {
  if (!node) return "";
  if (node.type === "text") return String(node.text || "");
  if (node.type !== "element" || !isBoxVisible(node)) return "";
  return (node.children || []).map(extractVisibleSnapshotText).join("");
}

export function collectVisibleToastTexts(snapshots) {
  const out = [];
  for (const snap of snapshots || []) {
    if (!snap || !(snap.width > 0 && snap.height > 0)) continue;
    const ancestors = Array.isArray(snap.ancestors) ? snap.ancestors : [];
    if (ancestors.length === 0 || !ancestors.every(isBoxVisible)) continue;
    const txt = normalizeText(extractVisibleSnapshotText(snap.tree));
    if (txt) out.push(txt);
  }
  return out;
}

export function countMatchingVisibleToasts(visibleTexts, needle) {
  const target = String(needle || "").toLowerCase();
  let count = 0;
  for (const txt of visibleTexts || []) {
    if (String(txt || "").toLowerCase().includes(target)) {
      count++;
    }
  }
  return count;
}

export function hasNewVisibleToast(beforeVisibleTexts, afterVisibleTexts, needle) {
  return (
    countMatchingVisibleToasts(afterVisibleTexts, needle) >
    countMatchingVisibleToasts(beforeVisibleTexts, needle)
  );
}

export function computePostFCPTBT(longTaskEntries, fcpMs) {
  const fcp = Number.isFinite(fcpMs) && fcpMs > 0 ? fcpMs : 0;
  let tbtMs = 0;
  let longTasks = 0;
  for (const entry of longTaskEntries || []) {
    if (!entry) continue;
    const start = Number(entry.startTime);
    const dur = Number(entry.duration);
    if (!Number.isFinite(start) || !Number.isFinite(dur) || dur <= 0) continue;
    const end = start + dur;
    if (end <= fcp) continue;
    const clipped = end - Math.max(start, fcp);
    if (clipped > 50) {
      tbtMs += clipped - 50;
      longTasks += 1;
    }
  }
  return { tbt_ms: tbtMs, long_tasks: longTasks };
}

export function verifyCatalogPostArchiveState({
  beforeIds,
  afterIds,
  archivedId,
  filterValue,
  activePageText,
  wantQuery,
  wantPage,
}) {
  const before = Array.isArray(beforeIds) ? beforeIds.map(String) : [];
  const after = Array.isArray(afterIds) ? afterIds.map(String) : [];
  const arch = String(archivedId || "");
  if (before.length === 0 || !before.includes(arch)) {
    return {
      ok: false,
      reason: `archived id ${JSON.stringify(arch)} not present in pre-archive rows ${JSON.stringify(before)}`,
    };
  }
  if (normalizeText(filterValue) !== normalizeText(wantQuery)) {
    return {
      ok: false,
      reason: `filter input=${JSON.stringify(filterValue)}, want ${JSON.stringify(wantQuery)}`,
    };
  }
  if (normalizeText(activePageText) !== String(wantPage)) {
    return {
      ok: false,
      reason: `active pagination=${JSON.stringify(activePageText)}, want ${JSON.stringify(String(wantPage))}`,
    };
  }
  const expected = before.filter((id) => id !== arch);
  if (after.length !== expected.length || expected.some((id, idx) => after[idx] !== id)) {
    return {
      ok: false,
      reason: `post-archive row IDs=${JSON.stringify(after)}, want ${JSON.stringify(expected)}`,
    };
  }
  return { ok: true, expectedIds: expected };
}

export function selectReportStacks(meta, allowedStacks, hasArtifacts) {
  const allowed = Array.isArray(allowedStacks) ? allowedStacks : [];
  if (Array.isArray(meta?.stacks)) {
    const manifest = new Set(meta.stacks.map((s) => String(s)));
    return allowed.filter((s) => manifest.has(s) && hasArtifacts(s));
  }
  return allowed.filter((s) => hasArtifacts(s));
}

export function isIgnorableBenchmarkUrl(url) {
  const u = String(url || "");
  if (!u) return true;
  if (u.startsWith("data:") || u.startsWith("blob:")) return true;
  return u.includes("/__bench/") || u.includes("/api/bench/") || u.includes("/__gofastr/sse");
}

export function classifyNavRequestPhase(req, paintedMs, behavioursMs) {
  const start = Number(req?.start_ms);
  const end = Number(req?.end_ms);
  const painted = Number.isFinite(paintedMs) ? paintedMs : Infinity;
  const behaviours = Number.isFinite(behavioursMs) ? Math.max(painted, behavioursMs) : painted;
  if (Number.isFinite(start) && start <= painted && (!Number.isFinite(end) || end <= painted + 5)) {
    return "before_paint";
  }
  if (Number.isFinite(start) && start <= behaviours) {
    return "before_behaviours";
  }
  return "after_behaviours";
}

export function summarizeStepRequests(requestLog, paintedMs, behavioursMs) {
  const out = {
    before_paint_reqs: 0,
    before_behaviours_reqs: 0,
    after_behaviours_reqs: 0,
    html_reqs: 0,
    css_reqs: 0,
    js_reqs: 0,
    other_reqs: 0,
  };
  for (const r of requestLog || []) {
    const phase = classifyNavRequestPhase(r, paintedMs, behavioursMs);
    r.phase = phase;
    out[`${phase}_reqs`] += 1;
    const kind = r.kind === "html" || r.kind === "css" || r.kind === "js" ? r.kind : "other";
    out[`${kind}_reqs`] += 1;
  }
  return out;
}
