import Link from "next/link";
import { getOverviewStats } from "@/lib/store";

export const dynamic = "force-dynamic";

export default function OverviewPage() {
  const st = getOverviewStats();
  return (
    <div className="flex flex-col gap-6">
      <section
        className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900 p-8"
        aria-label="PulseBench Operations"
      >
        <span className="inline-block text-xs font-semibold uppercase tracking-wider text-teal-700 dark:text-teal-400">
          PulseBench Full-UI
        </span>
        <h1 className="mt-2 text-3xl font-bold tracking-tight">PulseBench Operations</h1>
        <p className="mt-2 max-w-2xl text-slate-600 dark:text-slate-300">
          Apples-to-apples rich UI benchmark comparing design systems, modals, command palettes,
          charts, keyboard a11y, and runtime tree-shaking under 1 vCPU / 1 GiB.
        </p>
        <div className="mt-5 flex flex-wrap gap-3">
          <Link
            className="inline-flex items-center rounded-md bg-teal-700 px-4 py-2 text-sm font-medium text-white hover:bg-teal-800"
            href="/catalog"
          >
            Browse Catalog
          </Link>
          <Link
            className="inline-flex items-center rounded-md border border-slate-300 dark:border-slate-700 px-4 py-2 text-sm font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
            href="/settings"
          >
            Workspace Settings
          </Link>
        </div>
      </section>

      <section
        className="grid grid-cols-2 md:grid-cols-4 gap-4 rounded-xl border border-slate-200 dark:border-slate-800 p-5"
        aria-label="Fleet summary"
      >
        <div>
          <div className="text-xs text-slate-500">Active Services</div>
          <div className="mt-1 text-2xl font-bold">{st.total}</div>
        </div>
        <div>
          <div className="text-xs text-slate-500">Healthy</div>
          <div className="mt-1 text-2xl font-bold">{st.healthy}</div>
        </div>
        <div>
          <div className="text-xs text-slate-500">Favorited</div>
          <div className="mt-1 text-2xl font-bold">{st.favorited}</div>
        </div>
        <div>
          <div className="text-xs text-slate-500">Avg Latency</div>
          <div className="mt-1 text-2xl font-bold">{st.avgLatency} ms</div>
        </div>
      </section>

      <div className="grid md:grid-cols-2 gap-4">
        <div className="rounded-xl border border-slate-200 dark:border-slate-800 p-5">
          <h3 className="font-semibold">Cluster Health</h3>
          <p className="text-sm text-slate-500 mt-1">Live status summary across regions.</p>
          <div className="mt-3 flex flex-wrap gap-2">
            <span className="inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-semibold bg-emerald-100 text-emerald-800 dark:bg-emerald-950 dark:text-emerald-300">
              {st.healthy} healthy
            </span>
            <span className="inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-semibold bg-amber-100 text-amber-800 dark:bg-amber-950 dark:text-amber-300">
              {st.degraded} degraded
            </span>
            <span className="inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-semibold bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300">
              {st.maintenance} maintenance
            </span>
          </div>
        </div>
        <div className="rounded-xl border border-slate-200 dark:border-slate-800 p-5">
          <h3 className="font-semibold">On-Demand Components</h3>
          <p className="text-sm text-slate-500 mt-1">
            Tables, confirm modals, charts, tabs, copy buttons, password inputs, and form validation
            stay off this initial route.
          </p>
          <p className="mt-3 text-sm text-slate-600 dark:text-slate-300">
            Use the top nav or press Ctrl+K to jump directly to any service.
          </p>
        </div>
      </div>
    </div>
  );
}
