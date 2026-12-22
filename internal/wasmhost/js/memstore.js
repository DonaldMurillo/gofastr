// gofastrMemoryStore keeps what a disk writes in memory, for tests. It hands
// sectors out one at a time, as Durable Object storage does, and settles each
// write later, as IndexedDB does. The next write after failLater is set is
// refused then. reopen returns a store over what it holds.
function gofastrMemoryStore(held = {files: new Map(), sectors: new Map()}) {
  const copy = (data) => data.slice();
  const store = {
    held,
    writes: 0,
    failWrites: null,
    failLater: null,
    files: [...held.files.values()].map((f) => ({...f})),
    sectorSync: (id, i) => held.sectors.has(id) && held.sectors.get(id).has(i) ? copy(held.sectors.get(id).get(i)) : undefined,
    write(change) {
      store.writes++;
      if (store.failWrites) throw store.failWrites;
      if (store.failLater) {
        const why = store.failLater;
        store.failLater = null;
        return new Promise((_, reject) => setTimeout(reject, 0, why));
      }
      for (const id of change.dropped) {
        held.files.delete(id);
        held.sectors.delete(id);
      }
      for (const {sectors, keep, ...file} of change.files) {
        held.files.set(file.id, file);
        const have = held.sectors.get(file.id) || new Map();
        held.sectors.set(file.id, have);
        if (keep !== undefined) for (const i of have.keys()) if (i >= keep) have.delete(i);
        for (const [i, data] of sectors) have.set(i, copy(data));
        for (let i = 0; i < Math.ceil(file.size / 8192); i++) {
          if (!have.has(i)) throw new Error(`${file.path} was saved without its sector ${i}`);
        }
        const paths = [...held.files.values()].filter((f) => f.path === file.path);
        if (paths.length > 1) throw new Error(`${file.path} is saved twice`);
      }
      return new Promise((resolve) => setTimeout(resolve, 0));
    },
    reopen: () => gofastrMemoryStore(held),
  };
  return store;
}
