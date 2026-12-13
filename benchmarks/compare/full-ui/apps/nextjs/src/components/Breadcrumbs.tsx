"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";

export function Breadcrumbs() {
  const pathname = usePathname() || "/";
  const crumbs: Array<{ text: string; href?: string }> = [{ text: "Overview", href: "/" }];

  if (pathname === "/catalog") {
    crumbs.push({ text: "Catalog" });
  } else if (pathname.startsWith("/items/")) {
    const id = pathname.slice("/items/".length);
    crumbs.push({ text: "Catalog", href: "/catalog" });
    crumbs.push({ text: `Item #${id}` });
  } else if (pathname === "/settings") {
    crumbs.push({ text: "Settings" });
  } else {
    delete crumbs[0].href;
  }

  return (
    <nav aria-label="Breadcrumb" data-bench-crumbs="1">
      <ol className="flex items-center gap-2 text-sm text-slate-500 dark:text-slate-400">
        {crumbs.map((c, idx) => (
          <li key={idx} className="flex items-center gap-2">
            {idx > 0 && <span aria-hidden="true">/</span>}
            {c.href ? (
              <Link className="hover:text-slate-900 dark:hover:text-white" href={c.href}>
                {c.text}
              </Link>
            ) : (
              <span aria-current="page" className="text-slate-900 dark:text-white font-medium">
                {c.text}
              </span>
            )}
          </li>
        ))}
      </ol>
    </nav>
  );
}
