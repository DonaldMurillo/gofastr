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
      <ol className="breadcrumbs">
        {crumbs.map((c, idx) => (
          <li key={idx}>
            {c.href ? <Link href={c.href}>{c.text}</Link> : <span aria-current="page">{c.text}</span>}
          </li>
        ))}
      </ol>
    </nav>
  );
}
