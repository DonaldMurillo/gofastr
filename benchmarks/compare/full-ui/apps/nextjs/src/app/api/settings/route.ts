import { NextResponse } from "next/server";
import { updateSettings } from "@/lib/store";

function isSettingsSpace(ch: string): boolean {
  return ch === "\u0085" || ch === "\uFEFF" || /\s/.test(ch);
}

function trimSettingsField(s: string): string {
  let start = 0;
  let end = s.length;
  while (start < end && isSettingsSpace(s[start])) start++;
  while (end > start && isSettingsSpace(s[end - 1])) end--;
  return s.slice(start, end);
}

export async function POST(req: Request) {
  let name = "";
  let region = "us-east";
  let email = "";
  let apiKey = "";
  let maint = "";
  const ct = req.headers.get("content-type") || "";
  if (ct.includes("application/json")) {
    let raw: unknown;
    try {
      raw = await req.json();
    } catch {
      return NextResponse.json(
        {
          success: false,
          error: "Invalid JSON payload.",
          fields: { workspace_name: ["Workspace name must be at least 3 characters."] },
        },
        { status: 400 }
      );
    }
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
      return NextResponse.json(
        {
          success: false,
          error: "Invalid JSON payload.",
          fields: { workspace_name: ["Workspace name must be at least 3 characters."] },
        },
        { status: 400 }
      );
    }
    const body = raw as Record<string, unknown>;
    for (const k of ["workspace_name", "region", "alerts_email", "api_key", "maintenance_date"]) {
      if (body[k] !== undefined && typeof body[k] !== "string") {
        return NextResponse.json(
          {
            success: false,
            error: `Field ${k} must be a string.`,
            fields: { [k]: [`Field ${k} must be a string.`] },
          },
          { status: 400 }
        );
      }
    }
    name = typeof body.workspace_name === "string" ? trimSettingsField(body.workspace_name) : "";
    region = typeof body.region === "string" && body.region ? body.region : "us-east";
    email = typeof body.alerts_email === "string" ? trimSettingsField(body.alerts_email) : "";
    apiKey = typeof body.api_key === "string" ? body.api_key : "";
    maint = typeof body.maintenance_date === "string" ? body.maintenance_date : "";
  } else {
    const fd = await req.formData();
    name = trimSettingsField(String(fd.get("workspace_name") || ""));
    region = String(fd.get("region") || "us-east");
    email = trimSettingsField(String(fd.get("alerts_email") || ""));
    apiKey = String(fd.get("api_key") || "");
    maint = String(fd.get("maintenance_date") || "");
  }

  if (Array.from(name).length < 3) {
    return NextResponse.json(
      {
        success: false,
        error: "Workspace name must be at least 3 characters.",
        fields: { workspace_name: ["Workspace name must be at least 3 characters."] },
      },
      { status: 400 }
    );
  }
  if (region !== "us-east" && region !== "eu-west" && region !== "ap-south") {
    region = "us-east";
  }
  updateSettings({
    workspace_name: name,
    region,
    alerts_email: email,
    api_key: apiKey,
    maintenance_date: maint,
  });
  return NextResponse.json({ success: true, message: `Settings saved for ${name}` });
}
