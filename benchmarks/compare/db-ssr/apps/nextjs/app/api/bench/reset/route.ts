import { NextResponse } from "next/server";
import { resetComments } from "../../../../lib/db.mjs";

export const dynamic = "force-dynamic";

export function POST() {
  resetComments();
  return new NextResponse(null, { status: 204 });
}
