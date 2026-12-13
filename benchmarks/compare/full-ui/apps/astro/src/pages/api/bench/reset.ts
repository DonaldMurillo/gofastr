import type { APIRoute } from "astro";
import { resetStore } from "../../../lib/store";

export const POST: APIRoute = () => {
  if (process.env.BENCH_STATS !== "1") {
    return new Response("not found", { status: 404 });
  }
  resetStore();
  return new Response(null, { status: 204 });
};
