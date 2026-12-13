import Form from "next/form";
import Link from "next/link";
import { FavoriteButton } from "@/components/FavoriteButton";
import { listItems } from "@/lib/store";
import { firstQueryParam } from "@/lib/validation";
import styles from "./catalog.module.css";

export const dynamic = "force-dynamic";

function pageHref(q: string, category: string, page: number) {
  const params = new URLSearchParams();
  if (q) params.set("q", q);
  if (category) params.set("category", category);
  params.set("page", String(page));
  return `/catalog?${params.toString()}`;
}

function statusClass(status: string) {
  if (status === "healthy") return "badge--success";
  if (status === "degraded") return "badge--warning";
  return "badge--neutral";
}

export default async function CatalogPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const sp = await searchParams;
  const q = firstQueryParam(sp.q).trim();
  const category = firstQueryParam(sp.category).trim();
  const page = Number.parseInt(firstQueryParam(sp.page) || "1", 10) || 1;

  const data = listItems(q, category, page, 20);
  const pageNums = Array.from({ length: data.totalPages }, (_, i) => i + 1);

  return (
    <div className="stack">
      <h1>Service Catalog</h1>
      <Form className={styles.filterBar} action="/catalog" data-bench-filter-form="1">
        <div className={styles.field}>
          <label htmlFor="f-q">Search</label>
          <input
            id="f-q"
            name="q"
            type="text"
            defaultValue={q}
            placeholder="Filter by name, category, or region"
            data-bench-search="1"
          />
        </div>
        <div className={styles.field}>
          <label htmlFor="f-category">Category</label>
          <select id="f-category" name="category" defaultValue={category}>
            <option value="">All categories</option>
            <option value="compute">Compute</option>
            <option value="storage">Storage</option>
            <option value="network">Network</option>
            <option value="security">Security</option>
          </select>
        </div>
        <button type="submit" className="btn btn--primary">
          Apply Filters
        </button>
      </Form>

      <div className={styles.tableWrap} data-bench-table="1">
        <table>
          <caption>Registered services</caption>
          <thead>
            <tr>
              <th>Service</th>
              <th>Category</th>
              <th>Region</th>
              <th>Status</th>
              <th className={styles.num}>Latency</th>
              <th>Favorite</th>
            </tr>
          </thead>
          <tbody>
            {data.items.map((it) => (
              <tr key={it.id} id={it.slug}>
                <th>
                  <Link href={`/items/${it.id}`} data-bench-item-link={String(it.id)}>
                    {it.name}
                  </Link>
                </th>
                <td>{it.category}</td>
                <td>{it.region}</td>
                <td>
                  <span className={`badge ${statusClass(it.status)}`}>
                    <span className="badge-dot" />
                    {it.status}
                  </span>
                </td>
                <td className={styles.num}>{it.latencyMs} ms</td>
                <td>
                  <FavoriteButton id={it.id} initialFavorited={it.favorited} small />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        <div className={styles.summary}>
          {data.startIdx}–{data.endIdx} of {data.total} services
        </div>
      </div>

      <nav className={styles.pagination} aria-label="Pagination" data-bench-pagination="1">
        {data.page > 1 && <Link href={pageHref(q, category, data.page - 1)}>Previous</Link>}
        {pageNums.map((p) =>
          p === data.page ? (
            <span key={p} aria-current="page">
              {p}
            </span>
          ) : (
            <Link key={p} href={pageHref(q, category, p)}>
              {p}
            </Link>
          )
        )}
        {data.page < data.totalPages && (
          <Link href={pageHref(q, category, data.page + 1)}>Next</Link>
        )}
      </nav>
    </div>
  );
}
