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

export interface SettingsParseSuccess {
  ok: true;
  values: Record<string, string>;
}

export interface SettingsParseError {
  ok: false;
  status: 400 | 415;
  error: string;
  fields?: Record<string, string[]>;
}

export type SettingsParseResult = SettingsParseSuccess | SettingsParseError;

export async function parseSettingsRequest(
  req: Request,
  allowedFields: readonly string[]
): Promise<SettingsParseResult> {
  const mediaType = (req.headers.get("content-type") || "").split(";")[0].trim().toLowerCase();
  if (mediaType === "application/json") {
    let raw: unknown;
    try {
      raw = await req.json();
    } catch {
      return {
        ok: false,
        status: 400,
        error: "Invalid JSON payload.",
        fields: { workspace_name: ["Workspace name must be at least 3 characters."] },
      };
    }
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
      return {
        ok: false,
        status: 400,
        error: "Invalid JSON payload.",
        fields: { workspace_name: ["Workspace name must be at least 3 characters."] },
      };
    }
    const body = raw as Record<string, unknown>;
    const values: Record<string, string> = {};
    for (const k of allowedFields) {
      if (body[k] !== undefined && typeof body[k] !== "string") {
        return {
          ok: false,
          status: 400,
          error: `Field ${k} must be a string.`,
          fields: { [k]: [`Field ${k} must be a string.`] },
        };
      }
      if (typeof body[k] === "string") {
        values[k] = body[k];
      }
    }
    return { ok: true, values };
  }

  if (mediaType === "application/x-www-form-urlencoded" || mediaType === "multipart/form-data") {
    let fd: FormData;
    try {
      fd = await req.formData();
    } catch {
      return {
        ok: false,
        status: 400,
        error: "Invalid form payload.",
        fields: { workspace_name: ["Workspace name must be at least 3 characters."] },
      };
    }
    const values: Record<string, string> = {};
    for (const k of allowedFields) {
      const entry = fd.get(k);
      if (entry !== null && typeof entry !== "string") {
        return {
          ok: false,
          status: 400,
          error: `Field ${k} must be a string.`,
          fields: { [k]: [`Field ${k} must be a string.`] },
        };
      }
      if (typeof entry === "string") {
        values[k] = entry;
      }
    }
    return { ok: true, values };
  }

  return {
    ok: false,
    status: 415,
    error: "Unsupported media type.",
  };
}
