import type { APIRoute } from "astro";
import { resetComments } from "../../../lib/db.mjs";

export const POST: APIRoute = () => {
  resetComments();
  return new Response(null, { status: 204 });
};
