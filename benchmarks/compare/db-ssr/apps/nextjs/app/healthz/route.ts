import { NextResponse } from "next/server";
import { getHomeData } from "../../lib/db.mjs";

export const dynamic = "force-dynamic";

export function GET() {
  getHomeData();
  return new NextResponse("ok", { status: 200 });
}
