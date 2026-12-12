function isSettingsSpace(ch: string): boolean {
  return ch === "\u0085" || ch === "\uFEFF" || /\s/.test(ch);
}

export function trimSettingsField(s: string): string {
  let start = 0;
  let end = s.length;
  while (start < end && isSettingsSpace(s[start])) start++;
  while (end > start && isSettingsSpace(s[end - 1])) end--;
  return s.slice(start, end);
}

export function parsePositiveIntId(raw: string | undefined): number | null {
  if (typeof raw !== "string" || !/^[1-9]\d*$/.test(raw)) {
    return null;
  }
  const n = Number(raw);
  return Number.isSafeInteger(n) ? n : null;
}

export function firstQueryParam(v: string | string[] | undefined): string {
  if (Array.isArray(v)) return v[0] ?? "";
  return typeof v === "string" ? v : "";
}
