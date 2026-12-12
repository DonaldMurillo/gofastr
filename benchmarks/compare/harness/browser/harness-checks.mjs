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

function isSettingsSpace(ch) {
  return ch === "\u0085" || ch === "\uFEFF" || /\s/.test(ch);
}

export function trimSettingsField(s) {
  const str = String(s || "");
  let start = 0;
  let end = str.length;
  while (start < end && isSettingsSpace(str[start])) start++;
  while (end > start && isSettingsSpace(str[end - 1])) end--;
  return str.slice(start, end);
}
