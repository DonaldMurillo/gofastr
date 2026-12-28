import Link from "next/link";
import { getOverviewStats } from "@/lib/store";
import styles from "./page.module.css";

export const dynamic = "force-dynamic";

export default function OverviewPage() {
  const st = getOverviewStats();
  return (
    <div className="stack">
      <section className={styles.hero} aria-label="PulseBench Operations">
        <span className={styles.eyebrow}>PulseBench</span>
        <h1>PulseBench Operations</h1>
        <p>
          A multi-route service catalog benchmark comparing SSR, navigation deltas, and interactive
          updates under 1 vCPU / 1 GiB RAM.
        </p>
        <div className="cluster">
          <Link className="btn btn--primary" href="/catalog">
            Browse Catalog
          </Link>
          <Link className="btn" href="/settings">
            Workspace Settings
          </Link>
        </div>
      </section>

      <section className={styles.statStrip} aria-label="Fleet summary">
        <div className={styles.statCard}>
          <span className={styles.statLabel}>Total Services</span>
          <span className={styles.statValue}>{st.total}</span>
        </div>
        <div className={styles.statCard}>
          <span className={styles.statLabel}>Healthy</span>
          <span className={styles.statValue}>{st.healthy}</span>
        </div>
        <div className={styles.statCard}>
          <span className={styles.statLabel}>Favorited</span>
          <span className={styles.statValue}>{st.favorited}</span>
        </div>
        <div className={styles.statCard}>
          <span className={styles.statLabel}>Avg Latency</span>
          <span className={styles.statValue}>{st.avgLatency} ms</span>
        </div>
      </section>

      <div className={styles.grid2}>
        <div className="card">
          <h3>Cluster Health</h3>
          <p className="card-desc">Live status summary across regions.</p>
          <div className="cluster" style={{ marginTop: "0.75rem" }}>
            <span className="badge badge--success">
              <span className="badge-dot" />
              {st.healthy} healthy
            </span>
            <span className="badge badge--warning">
              <span className="badge-dot" />
              {st.degraded} degraded
            </span>
            <span className="badge badge--neutral">
              <span className="badge-dot" />
              {st.maintenance} maintenance
            </span>
          </div>
        </div>
        <div className="card">
          <h3>Runtime Delivery</h3>
          <p className="card-desc">
            This overview route intentionally omits tables, tabs, disclosures, and forms so
            first-load CSS and JS stay minimal.
          </p>
          <p>
            Navigate to Catalog, Item Detail, or Settings to observe on-demand asset loading.
          </p>
        </div>
      </div>
    </div>
  );
}
