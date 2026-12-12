import type { APIRoute } from "astro";
import { toggleFavorite } from "../../../../lib/store";
import { parsePositiveIntId } from "../../../../lib/validation";

export const POST: APIRoute = ({ params }) => {
  const numId = parsePositiveIntId(params.id);
  if (numId === null) {
    return Response.json({ error: "invalid id" }, { status: 400 });
  }
  const it = toggleFavorite(numId);
  if (!it) {
    return Response.json({ error: "not found" }, { status: 404 });
  }
  return Response.json({ id: it.id, favorited: it.favorited });
};
