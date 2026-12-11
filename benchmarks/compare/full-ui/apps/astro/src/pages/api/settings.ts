import type { APIRoute } from "astro";
import { updateSettings } from "../../lib/store";

export const POST: APIRoute = async ({ request }) => {
  let name = "";
  let region = "us-east";
  let email = "";
  let apiKey = "";
  let maint = "";
  const ct = request.headers.get("content-type") || "";
  if (ct.includes("application/json")) {
    const body = (await request.json().catch(() => ({}))) as {
      workspace_name?: string;
      region?: string;
      alerts_email?: string;
      api_key?: string;
      maintenance_date?: string;
    };
    name = (body.workspace_name || "").trim();
    region = body.region || "us-east";
    email = (body.alerts_email || "").trim();
    apiKey = body.api_key || "";
    maint = body.maintenance_date || "";
  } else {
    const fd = await request.formData();
    name = String(fd.get("workspace_name") || "").trim();
    region = String(fd.get("region") || "us-east");
    email = String(fd.get("alerts_email") || "").trim();
    apiKey = String(fd.get("api_key") || "");
    maint = String(fd.get("maintenance_date") || "");
  }

  if (name.length < 3) {
    return Response.json(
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
  return Response.json({ success: true, message: `Settings saved for ${name}` });
};
