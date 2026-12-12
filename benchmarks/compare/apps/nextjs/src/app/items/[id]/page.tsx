import { notFound } from "next/navigation";
import { FavoriteButton } from "@/components/FavoriteButton";
import { ItemTabs } from "@/components/ItemTabs";
import { getItem } from "@/lib/store";
import { parsePositiveIntId } from "@/lib/validation";
import styles from "./item.module.css";

export const dynamic = "force-dynamic";

function statusClass(status: string) {
  if (status === "healthy") return "badge--success";
  if (status === "degraded") return "badge--warning";
  return "badge--neutral";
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
    <div className="stack">
      <div className="card">
        <div className="card-header">
          <div>
            <h1>{it.name}</h1>
            <p className="card-desc">
              {it.category} · {it.region} · {it.version}
            </p>
          </div>
          <FavoriteButton id={it.id} initialFavorited={it.favorited} />
        </div>
        <div className="cluster">
          <span className={`badge ${statusClass(it.status)}`}>
            <span className="badge-dot" />
            {it.status}
          </span>
          <span className="badge badge--info">{it.latencyMs} ms p50</span>
          <span className="badge badge--neutral">Owner: {it.owner}</span>
        </div>
      </div>

      <ItemTabs
        overview={`${it.name} serves traffic in ${it.region} under the ${it.owner} team.`}
        metrics={`Steady-state p50 latency is ${it.latencyMs} ms across 1 vCPU / 1 GiB nodes.`}
        audit={`Release ${it.version} verified with zero failing health checks.`}
      />

      <details className={styles.disclosure} data-bench-disclosure="1">
        <summary>Technical specifications</summary>
        <p>
          Slug: {it.slug} | Category: {it.category} | Region: {it.region} | Version: {it.version}
        </p>
      </details>
    </div>
  );
}
