// gofastrCookies keeps the cookies a service worker may not see. A browser
// shows a worker neither Set-Cookie nor Cookie, so the app's HttpOnly cookies
// live here, saved through save. The others go to the browser's own cookies
// through store, a CookieStore, where the page's scripts read them.
function gofastrCookies(saved, save, store, now = Date.now) {
  const jar = new Map(saved);
  const key = (c) => `${c.name};${c.path}`;
  const live = (c) => c.expires === null || c.expires > now();
  const under = (path, base) => path === base || path.startsWith(base.endsWith("/") ? base : base + "/");

  function parse(line, requestPath) {
    const [pair, ...attributes] = line.split(";");
    const eq = pair.indexOf("=");
    const c = {name: pair.slice(0, eq).trim(), value: pair.slice(eq + 1).trim(), expires: null, httpOnly: false, sameSite: "lax",
      path: requestPath.slice(0, requestPath.lastIndexOf("/")) || "/"};
    if (eq < 1) return null;
    let maxAge = null;
    for (const attribute of attributes) {
      const at = attribute.indexOf("=");
      const name = (at < 0 ? attribute : attribute.slice(0, at)).trim().toLowerCase();
      const value = at < 0 ? "" : attribute.slice(at + 1).trim();
      if (name === "httponly") c.httpOnly = true;
      else if (name === "path" && value.startsWith("/")) c.path = value;
      else if (name === "samesite") c.sameSite = value.toLowerCase();
      else if (name === "expires" && !isNaN(Date.parse(value))) c.expires = Date.parse(value);
      else if (name === "max-age" && /^-?\d+$/.test(value)) maxAge = Number(value);
    }
    if (maxAge !== null) c.expires = maxAge > 0 ? now() + maxAge * 1000 : 0;
    return c;
  }

  return {
    // take stores the Set-Cookie lines of a response to requestPath.
    async take(lines, requestPath) {
      let changed = false;
      for (const line of lines) {
        const c = parse(line, requestPath);
        if (!c) continue;
        if (!c.httpOnly && store) {
          try {
            if (live(c)) await store.set({name: c.name, value: c.value, path: c.path, expires: c.expires, sameSite: c.sameSite});
            else await store.delete({name: c.name, path: c.path});
            changed = jar.delete(key(c)) || changed;
            continue;
          } catch {}
        }
        if (live(c)) jar.set(key(c), c);
        else jar.delete(key(c));
        changed = true;
      }
      if (changed) await save([...jar]);
    },
    // header is the Cookie header for a request. site is its Sec-Fetch-Site
    // and safe says a cross-site one is a link followed to a page, the one
    // case a SameSite=Lax cookie goes along with.
    async header(path, site, safe) {
      const sent = (c) => site !== "cross-site" || c.sameSite === "none" || c.sameSite !== "strict" && safe;
      const all = [...jar.values()].filter((c) => live(c) && under(path, c.path) && sent(c));
      if (store && (site !== "cross-site" || safe)) {
        for (const c of await store.getAll()) if (!all.some((have) => have.name === c.name)) all.push({name: c.name, value: c.value, path: "/"});
      }
      return all.sort((a, b) => b.path.length - a.path.length).map((c) => c.name ? `${c.name}=${c.value}` : c.value).join("; ");
    },
  };
}
