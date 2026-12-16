import { NextResponse } from "next/server";
import { collectBenchStats } from "@/lib/stats";

export const dynamic = "force-dynamic";

export async function GET() {
  if (process.env.BENCH_STATS !== "1") {
    return new Response("not found", { status: 404 });
  }
  return NextResponse.json(collectBenchStats(), {
    headers: { "Cache-Control": "no-store" },
  });
}
