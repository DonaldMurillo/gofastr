import Form from "next/form";
import Link from "next/link";
import { RowActions } from "@/components/RowActions";
import { listItems } from "@/lib/store";
import { firstQueryParam } from "@/lib/validation";

export const dynamic = "force-dynamic";

function pageHref(q: string, category: string, page: number) {
  const params = new URLSearchParams();
  if (q) params.set("q", q);
  if (category) params.set("category", category);
  params.set("page", String(page));
  return `/catalog?${params.toString()}`;
}

function statusClass(status: string) {
  if (status === "healthy") return "bg-emerald-100 text-emerald-800 dark:bg-emerald-950 dark:text-emerald-300";
  if (status === "degraded") return "bg-amber-100 text-amber-800 dark:bg-amber-950 dark:text-amber-300";
  return "bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300";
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
    <div className="flex flex-col gap-5">
      <h1 className="text-2xl font-bold">Service Catalog</h1>
      <Form
        className="flex flex-wrap items-end gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900 p-4"
        action="/catalog"
        data-bench-filter-form="1"
      >
        <div className="flex flex-col gap-1 min-w-56">
          <label htmlFor="f-q" className="text-xs font-medium">
            Search
          </label>
          <input
            id="f-q"
            name="q"
            type="text"
            defaultValue={q}
            placeholder="Filter by name, category, or region"
            data-bench-search="1"
            className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-1.5 text-sm"
          />
        </div>
        <div className="flex flex-col gap-1 min-w-44">
          <label htmlFor="f-category" className="text-xs font-medium">
            Category
          </label>
          <select
            id="f-category"
            name="category"
            defaultValue={category}
            className="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-1.5 text-sm"
          >
            <option value="">All categories</option>
            <option value="compute">Compute</option>
            <option value="storage">Storage</option>
            <option value="network">Network</option>
            <option value="security">Security</option>
          </select>
        </div>
        <button
          type="submit"
          className="rounded-md bg-teal-700 px-4 py-1.5 text-sm font-medium text-white hover:bg-teal-800"
        >
          Apply Filters
        </button>
      </Form>

      <div
        className="overflow-x-auto rounded-xl border border-slate-200 dark:border-slate-800"
        data-bench-table="1"
      >
        <table className="w-full text-left text-sm">
          <caption className="border-b border-slate-200 dark:border-slate-800 px-4 py-3 text-left font-semibold">
            Registered services
          </caption>
          <thead className="bg-slate-50 dark:bg-slate-900 text-xs uppercase text-slate-500">
            <tr>
              <th className="px-4 py-2.5">Service</th>
              <th className="px-4 py-2.5">Category</th>
              <th className="px-4 py-2.5">Region</th>
              <th className="px-4 py-2.5">Status</th>
              <th className="px-4 py-2.5 text-right">Latency</th>
              <th className="px-4 py-2.5">Actions</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-200 dark:divide-slate-800">
            {data.items.map((it) => (
              <tr key={it.id} id={it.slug}>
                <th className="px-4 py-2.5 font-medium">
                  <Link
                    className="text-teal-700 dark:text-teal-400 hover:underline"
                    href={`/items/${it.id}`}
                    data-bench-item-link={String(it.id)}
                  >
                    {it.name}
                  </Link>
                </th>
                <td className="px-4 py-2.5">{it.category}</td>
                <td className="px-4 py-2.5">{it.region}</td>
                <td className="px-4 py-2.5">
                  <span className={`inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-semibold ${statusClass(it.status)}`}>
                    {it.status}
                  </span>
                </td>
                <td className="px-4 py-2.5 text-right tabular-nums">{it.latencyMs} ms</td>
                <td className="px-4 py-2.5">
                  <RowActions id={it.id} name={it.name} initialFavorited={it.favorited} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        <div className="border-t border-slate-200 dark:border-slate-800 px-4 py-2.5 text-xs text-slate-500">
          {data.startIdx}–{data.endIdx} of {data.total} services
        </div>
      </div>

      <nav className="flex items-center gap-1.5" aria-label="Pagination" data-bench-pagination="1">
        {data.page > 1 && (
          <Link
            className="rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs"
            href={pageHref(q, category, data.page - 1)}
          >
            Previous
          </Link>
        )}
        {pageNums.map((p) =>
          p === data.page ? (
            <span
              key={p}
              className="rounded-md bg-teal-700 px-2.5 py-1 text-xs font-medium text-white"
              aria-current="page"
            >
              {p}
            </span>
          ) : (
            <Link
              key={p}
              className="rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs"
              href={pageHref(q, category, p)}
            >
              {p}
            </Link>
          )
        )}
        {data.page < data.totalPages && (
          <Link
            className="rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs"
            href={pageHref(q, category, data.page + 1)}
          >
            Next
          </Link>
        )}
      </nav>
    </div>
  );
}
