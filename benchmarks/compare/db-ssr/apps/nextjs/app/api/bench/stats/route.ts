import { NextResponse } from "next/server";
import { collectStats } from "../../../../lib/stats.mjs";

export const dynamic = "force-dynamic";

export function GET() {
  return NextResponse.json(collectStats("nextjs"), { headers: { "Cache-Control": "no-store" } });
}
