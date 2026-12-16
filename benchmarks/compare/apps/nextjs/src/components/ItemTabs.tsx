"use client";

import { useState } from "react";
import styles from "@/app/items/[id]/item.module.css";

export function ItemTabs({
  overview,
  metrics,
  audit,
}: {
  overview: string;
  metrics: string;
  audit: string;
}) {
  const [active, setActive] = useState(0);
  const tabs = [
    { label: "Overview", content: overview },
    { label: "Metrics", content: metrics },
    { label: "Audit", content: audit },
  ];

  return (
    <div className={styles.tabs} data-bench-tabs="1">
      <div className={styles.tabList} role="tablist">
        {tabs.map((t, i) => (
          <button
            key={t.label}
            type="button"
            className={styles.tabBtn}
            role="tab"
            aria-selected={active === i ? "true" : "false"}
            onClick={() => setActive(i)}
          >
            {t.label}
          </button>
        ))}
      </div>
      {tabs.map((t, i) => (
        <div key={t.label} className={styles.tabPanel} role="tabpanel" hidden={active !== i}>
          <p>{t.content}</p>
        </div>
      ))}
    </div>
  );
}
