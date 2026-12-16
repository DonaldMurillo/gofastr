import type { APIRoute } from "astro";
import { collectStats } from "../../../lib/stats.mjs";

export const GET: APIRoute = () => {
  return new Response(JSON.stringify(collectStats("astro")), {
    status: 200,
    headers: { "Content-Type": "application/json", "Cache-Control": "no-store" },
  });
};
