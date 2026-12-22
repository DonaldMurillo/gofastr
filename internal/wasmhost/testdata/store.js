const out = [];
const O = {rw: 2, create: 64};
const db = await open();
let durability = new Set(), refuse = false;
const watched = {transaction(names, mode, options) {
  durability.add(options.durability);
  const tx = db.transaction(names, mode, options);
  if (refuse) setTimeout(() => tx.abort());
  refuse = false;
  return tx;
}};
const all = (name) => new Promise((resolve) => {
  db.transaction(name).objectStore(name).getAllKeys().onsuccess = ({target}) => resolve(target.result);
});
const held = async () => `${(await all("files")).length} files, sectors ${(await all("sectors")).map(([, i]) => i).join(" ")}`;
const write = (fs, path, size) => {
  const fd = fs.openSync(path, O.rw | O.create, 0o600);
  fs.writeSync(fd, new Uint8Array(size).fill(7), 0, size, 0);
  fs.closeSync(fd);
};

const first = disk(await store(watched));
write(first, "/a", 20_000);
write(first, "/b", 10);
await first.flush();
out.push(await held());
first.truncateSync("/a", 10);
first.unlinkSync("/b");
await first.flush();
out.push(await held());

const second = disk(await store(watched));
out.push(`/a ${second.statSync("/a").size} bytes`, `durability ${[...durability].join(" ")}`);
write(second, "/a", 9_000);
refuse = true;
const lost = [second.flush()];
write(second, "/c", 10);
lost.push(second.flush());
const ends = await Promise.allSettled(lost);
out.push(ends.every(({status}) => status === "rejected") ? "both refused" : JSON.stringify(ends), await held());

const third = disk(await store(watched));
out.push(`/a ${third.statSync("/a").size} bytes`);
write(first, "/d", 10);
out.push(await first.flush().then(() => "saved", (err) => err.message.split(": ")[1]));
return out;
