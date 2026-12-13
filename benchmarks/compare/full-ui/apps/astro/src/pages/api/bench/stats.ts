import type { APIRoute } from "astro";
import { collectBenchStats } from "../../../lib/stats";

export const GET: APIRoute = () => {
  if (process.env.BENCH_STATS !== "1") {
    return new Response("not found", { status: 404 });
  }
  return Response.json(collectBenchStats(), {
    headers: { "Cache-Control": "no-store" },
  });
};
