import type { APIRoute } from "astro";
import { archiveItem } from "../../../../lib/store";

export const POST: APIRoute = ({ params }) => {
  const numId = Number.parseInt(params.id || "", 10);
  if (!Number.isFinite(numId)) {
    return Response.json({ error: "invalid id" }, { status: 400 });
  }
  const it = archiveItem(numId);
  if (!it) {
    return Response.json({ error: "not found" }, { status: 404 });
  }
  return Response.json({ id: it.id, archived: true });
};
