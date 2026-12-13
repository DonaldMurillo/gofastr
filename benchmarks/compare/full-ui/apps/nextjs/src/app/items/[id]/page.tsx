import { notFound } from "next/navigation";
import {
  CopySlugButton,
  DetailFavoriteButton,
  ItemInteractivePanels,
} from "@/components/ItemDetailWidgets";
import { getItem } from "@/lib/store";
import { parsePositiveIntId } from "@/lib/validation";

export const dynamic = "force-dynamic";

function statusClass(status: string) {
  if (status === "healthy") return "bg-emerald-100 text-emerald-800 dark:bg-emerald-950 dark:text-emerald-300";
  if (status === "degraded") return "bg-amber-100 text-amber-800 dark:bg-amber-950 dark:text-amber-300";
  return "bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300";
}

function LineChartSVG({ values }: { values: number[] }) {
  const maxVal = Math.max(1, ...values);
  const w = 640;
  const h = 200;
  const pad = 24;
  const pts = values.map((v, i) => {
    const x = pad + (i / (values.length - 1)) * (w - 2 * pad);
    const y = h - pad - (v / maxVal) * (h - 2 * pad);
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  });
  const area = `${pad.toFixed(1)},${(h - pad).toFixed(1)} ${pts.join(" ")} ${(w - pad).toFixed(1)},${(h - pad).toFixed(1)}`;

  return (
    <svg viewBox="0 0 640 200" className="w-full h-48 text-teal-600 dark:text-teal-400" role="img" aria-label="24h latency chart">
      <polygon points={area} fill="currentColor" fillOpacity="0.12" />
      <polyline points={pts.join(" ")} fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinejoin="round" strokeLinecap="round" />
    </svg>
  );
}

export default async function ItemDetailPage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  const numId = parsePositiveIntId(id);
  const it = numId !== null ? getItem(numId) : undefined;
  if (!it) notFound();

  return (
    <div className="flex flex-col gap-6">
      <div className="rounded-xl border border-slate-200 dark:border-slate-800 p-6">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div>
            <h1 className="text-2xl font-bold">{it.name}</h1>
            <p className="mt-1 text-sm text-slate-500">
              {it.category} · {it.region} · {it.version}
            </p>
          </div>
          <div className="flex items-center gap-2">
            <CopySlugButton slug={it.slug} />
            <DetailFavoriteButton id={it.id} initialFavorited={it.favorited} />
          </div>
        </div>
        <div className="mt-4 flex flex-wrap items-center gap-2">
          <span className={`rounded-full px-2.5 py-0.5 text-xs font-semibold ${statusClass(it.status)}`}>
            {it.status}
          </span>
          <span className="rounded-full bg-sky-100 text-sky-800 dark:bg-sky-950 dark:text-sky-300 px-2.5 py-0.5 text-xs font-semibold">
            {it.latencyMs} ms p50
          </span>
          <span className="rounded-full bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300 px-2.5 py-0.5 text-xs font-semibold">
            Owner: {it.owner}
          </span>
          <code id="service-slug" className="rounded bg-slate-100 dark:bg-slate-800 px-2 py-0.5 text-xs">
            {it.slug}
          </code>
        </div>
      </div>

      <div className="rounded-xl border border-slate-200 dark:border-slate-800 p-6">
        <h2 className="text-base font-semibold mb-3">24h Latency (ms)</h2>
        <div data-bench-chart="1">
          <LineChartSVG values={it.latencyHistory} />
        </div>
      </div>

      <ItemInteractivePanels
        overview={`${it.name} serves traffic in ${it.region} under the ${it.owner} team.`}
        metrics={`Steady-state p50 latency is ${it.latencyMs} ms across 1 vCPU / 1 GiB nodes.`}
        audit={`Release ${it.version} verified with zero failing health checks.`}
        specs={`Slug: ${it.slug} | Category: ${it.category} | Region: ${it.region} | Version: ${it.version}`}
      />
    </div>
  );
}
