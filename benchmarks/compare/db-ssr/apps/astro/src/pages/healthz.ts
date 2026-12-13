import type { APIRoute } from "astro";
import { getHomeData } from "../lib/db.mjs";

export const GET: APIRoute = () => {
  getHomeData();
  return new Response("ok", { status: 200 });
};
