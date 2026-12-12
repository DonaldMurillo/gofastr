export interface ServiceItem {
  id: number;
  slug: string;
  name: string;
  category: string;
  region: string;
  status: "healthy" | "degraded" | "maintenance";
  latencyMs: number;
  favorited: boolean;
  owner: string;
  version: string;
}

export interface WorkspaceSettings {
  workspace_name: string;
  region: string;
  alerts_email: string;
}

interface StoreState {
  items: ServiceItem[];
  settings: WorkspaceSettings;
}

const globalForStore = globalThis as unknown as { __pulsebenchStore?: StoreState };

function buildInitialState(): StoreState {
  const prefixes = ["Alpha", "Beta", "Gamma", "Delta", "Epsilon"];
  const nouns = ["Service", "Pipeline", "Worker", "Gateway"];
  const categories = ["compute", "storage", "network", "security"];
  const regions = ["us-east", "eu-west", "ap-south"];
  const owners = ["platform", "core-infra", "edge", "secops"];

  const items: ServiceItem[] = [];
  for (let i = 0; i < 200; i++) {
    const id = i + 1;
    let status: ServiceItem["status"] = "healthy";
    if (id % 20 === 0) status = "maintenance";
    else if (id % 7 === 0) status = "degraded";
    items.push({
      id,
      slug: `item-${String(id).padStart(3, "0")}`,
      name: `${prefixes[i % prefixes.length]} ${nouns[i % nouns.length]} ${String(id).padStart(3, "0")}`,
      category: categories[i % categories.length],
      region: regions[i % regions.length],
      status,
      latencyMs: 12 + ((id * 7) % 180),
      favorited: id % 5 === 0,
      owner: owners[i % owners.length],
      version: `v2.${id % 9}.${id % 15}`,
    });
  }
  return {
    items,
    settings: {
      workspace_name: "PulseBench Production",
      region: "us-east",
      alerts_email: "ops@pulsebench.example",
    },
  };
}

function getState(): StoreState {
  if (!globalForStore.__pulsebenchStore) {
    globalForStore.__pulsebenchStore = buildInitialState();
  }
  return globalForStore.__pulsebenchStore;
}

export function resetStore(): void {
  globalForStore.__pulsebenchStore = buildInitialState();
}

export function getOverviewStats() {
  const { items } = getState();
  let healthy = 0;
  let degraded = 0;
  let maintenance = 0;
  let favorited = 0;
  let sumLatency = 0;
  for (const it of items) {
    sumLatency += it.latencyMs;
    if (it.favorited) favorited++;
    if (it.status === "healthy") healthy++;
    else if (it.status === "degraded") degraded++;
    else maintenance++;
  }
  return {
    total: items.length,
    healthy,
    degraded,
    maintenance,
    favorited,
    avgLatency: items.length ? Math.floor(sumLatency / items.length) : 0,
  };
}

export function listItems(query: string, category: string, page: number, pageSize = 20) {
  const { items } = getState();
  const q = query.trim().toLowerCase();
  const cat = category.trim().toLowerCase();

  const matched = items.filter((it) => {
    if (cat && cat !== "all" && it.category !== cat) return false;
    if (
      q &&
      !it.name.toLowerCase().includes(q) &&
      !it.category.includes(q) &&
      !it.region.includes(q)
    ) {
      return false;
    }
    return true;
  });

  const total = matched.length;
  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(Math.max(1, page || 1), totalPages);
  const start = (safePage - 1) * pageSize;
  const slice = matched.slice(start, start + pageSize);

  return {
    items: slice,
    total,
    totalPages,
    page: safePage,
    startIdx: total > 0 ? start + 1 : 0,
    endIdx: total > 0 ? start + slice.length : 0,
  };
}

export function getItem(id: number): ServiceItem | undefined {
  const { items } = getState();
  if (id < 1 || id > items.length) return undefined;
  return items[id - 1];
}

export function toggleFavorite(id: number): ServiceItem | undefined {
  const it = getItem(id);
  if (!it) return undefined;
  it.favorited = !it.favorited;
  return it;
}

export function getSettings(): WorkspaceSettings {
  return { ...getState().settings };
}

export function updateSettings(next: WorkspaceSettings): void {
  getState().settings = { ...next };
}
