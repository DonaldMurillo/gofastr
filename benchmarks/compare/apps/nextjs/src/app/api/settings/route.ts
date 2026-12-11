import { NextResponse } from "next/server";
import { updateSettings } from "@/lib/store";

export async function POST(req: Request) {
  let name = "";
  let region = "us-east";
  let email = "";
  const ct = req.headers.get("content-type") || "";
  if (ct.includes("application/json")) {
    const body = (await req.json().catch(() => ({}))) as {
      workspace_name?: string;
      region?: string;
      alerts_email?: string;
    };
    name = (body.workspace_name || "").trim();
    region = body.region || "us-east";
    email = (body.alerts_email || "").trim();
  } else {
    const fd = await req.formData();
    name = String(fd.get("workspace_name") || "").trim();
    region = String(fd.get("region") || "us-east");
    email = String(fd.get("alerts_email") || "").trim();
  }

  if (name.length < 3) {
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
  updateSettings({ workspace_name: name, region, alerts_email: email });
  return NextResponse.json({ success: true, message: `Settings saved for ${name}` });
}
