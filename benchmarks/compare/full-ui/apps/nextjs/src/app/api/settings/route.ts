import { NextResponse } from "next/server";
import { updateSettings } from "@/lib/store";
import { parseSettingsRequest, trimSettingsField } from "@/lib/validation";

const SETTINGS_FIELDS = [
  "workspace_name",
  "region",
  "alerts_email",
  "api_key",
  "maintenance_date",
] as const;

export async function POST(req: Request) {
  const parsed = await parseSettingsRequest(req, SETTINGS_FIELDS);
  if (!parsed.ok) {
    return NextResponse.json(
      parsed.fields
        ? { success: false, error: parsed.error, fields: parsed.fields }
        : { success: false, error: parsed.error },
      { status: parsed.status }
    );
  }

  const name = trimSettingsField(parsed.values.workspace_name || "");
  let region = parsed.values.region || "us-east";
  const email = trimSettingsField(parsed.values.alerts_email || "");
  const apiKey = parsed.values.api_key || "";
  const maint = parsed.values.maintenance_date || "";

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
