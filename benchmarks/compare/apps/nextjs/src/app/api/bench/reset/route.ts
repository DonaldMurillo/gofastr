import { resetStore } from "@/lib/store";

export const dynamic = "force-dynamic";

export async function POST() {
  if (process.env.BENCH_STATS !== "1") {
    return new Response("not found", { status: 404 });
  }
  resetStore();
  return new Response(null, { status: 204 });
}
