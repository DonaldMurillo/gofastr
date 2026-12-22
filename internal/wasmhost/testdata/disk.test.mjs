import test from "node:test";
import assert from "node:assert/strict";
import * as real from "node:fs";
import {tmpdir} from "node:os";

// The disk's own flags, as real.constants are those of the machine.
const O = {O_RDONLY: 0, ...gofastrDisk(gofastrMemoryStore()).constants};

// random is a small seeded generator, so a failure names a run to repeat.
function random(seed) {
  return (n) => {
    seed = Math.imul(seed ^ seed >>> 15, 0x2c1b3c6d) + 0x9e3779b9 | 0;
    return ((seed ^ seed >>> 13) >>> 0) % n;
  };
}

for (const seed of [1, 2, 3, 4, 5, 6, 7, 8]) {
  test(`behaves as Linux's file system does, seed ${seed}`, {skip: process.platform !== "linux"}, async () => {
    const O = real.constants, root = real.mkdtempSync(tmpdir() + "/disk-");
    let store = gofastrMemoryStore(), disk = gofastrDisk(store);
    const pick = random(seed), names = ["/a", "/b", "/d", "/d/a", "/d/e", "/d/e/f", "/g/h"];
    const name = () => names[pick(names.length)];
    const both = (what, call) => {
      const result = (fs, at) => {
        try {
          return call(fs, (p) => at + p);
        } catch (err) {
          return err.code === "EPERM" ? "EISDIR" : err.code;
        }
      };
      const want = result(real, root), got = result(disk, "");
      assert.deepEqual(got, want, what);
    };
    const withFile = (fs, path, flags, use) => {
      const fd = fs.openSync(path, flags, 0o644);
      try {
        return use(fd);
      } finally {
        fs.closeSync(fd);
      }
    };
    const bytes = (n) => new Uint8Array(n).map((_, i) => i * 7 + n);
    for (let step = 0; step < 400; step++) {
      const p = name(), q = name(), at = pick(30_000), n = pick(20_000);
      const note = `step ${step} ${p} ${q} ${at} ${n}`;
      switch (pick(9)) {
        case 0: both("mkdir " + note, (fs, w) => void fs.mkdirSync(w(p), 0o755)); break;
        case 1: both("rmdir " + note, (fs, w) => fs.rmdirSync(w(p))); break;
        case 2: both("unlink " + note, (fs, w) => fs.unlinkSync(w(p))); break;
        case 3: both("rename " + note, (fs, w) => fs.renameSync(w(p), w(q))); break;
        case 4: both("truncate " + note, (fs, w) => withFile(fs, w(p), O.O_RDWR, (fd) => fs.ftruncateSync(fd, at))); break;
        case 5: both("append " + note, (fs, w) => withFile(fs, w(p), O.O_WRONLY | O.O_CREAT | O.O_APPEND, (fd) => fs.writeSync(fd, bytes(n), 0, n, null))); break;
        case 6:
        case 7: both("write " + note, (fs, w) => withFile(fs, w(p), O.O_RDWR | O.O_CREAT, (fd) => fs.writeSync(fd, bytes(n), 0, n, at))); break;
        case 8: both("create " + note, (fs, w) => withFile(fs, w(p), O.O_RDWR | O.O_CREAT | O.O_EXCL, () => "made")); break;
      }
      both("read " + note, (fs, w) => withFile(fs, w(p), O.O_RDONLY, (fd) => {
        const s = fs.fstatSync(fd);
        if (s.isDirectory()) return fs.readdirSync(w(p)).sort();
        const out = Buffer.alloc(s.size + 10);
        return [s.size, fs.readSync(fd, out, 0, out.length, 0), out.toString("base64")];
      }));
      if (pick(10) === 0) await disk.flush();
      if (pick(40) === 0) {
        await disk.flush();
        disk = gofastrDisk(store = store.reopen());
      }
    }
    real.rmSync(root, {recursive: true});
  });
}

const write = (disk, path, text) => {
  const fd = disk.openSync(path, O.O_RDWR | O.O_CREAT | O.O_TRUNC, 0o600);
  disk.writeSync(fd, new TextEncoder().encode(text), 0, text.length, 0);
  disk.closeSync(fd);
};
const read = (disk, path) => {
  const fd = disk.openSync(path, O.O_RDONLY), out = new Uint8Array(disk.fstatSync(fd).size);
  disk.readSync(fd, out, 0, out.length, 0);
  disk.closeSync(fd);
  return new TextDecoder().decode(out);
};

test("nothing under /tmp is stored", async () => {
  const store = gofastrMemoryStore(), disk = gofastrDisk(store);
  write(disk, "/tmp/scratch", "x");
  assert.equal(disk.flush(), undefined);
  assert.equal(store.writes, 0);
  disk.renameSync("/tmp/scratch", "/kept");
  await disk.flush();
  assert.equal(read(gofastrDisk(store.reopen()), "/kept"), "x");
});

test("an unsaved file moved under /tmp is not stored until it is moved back", async () => {
  const store = gofastrMemoryStore(), disk = gofastrDisk(store);
  const fd = disk.openSync("/scratch", 66);
  disk.writeSync(fd, Buffer.from("x"), 0, 1, null);
  disk.renameSync("/scratch", "/tmp/scratch");
  assert.equal(disk.flush(), undefined);
  assert.equal(store.writes, 0);
  disk.renameSync("/tmp/scratch", "/kept");
  await disk.flush();
  assert.equal(read(gofastrDisk(store.reopen()), "/kept"), "x");
});

test("a file removed while open can still be read", async () => {
  const store = gofastrMemoryStore();
  let disk = gofastrDisk(store);
  write(disk, "/open", "still here");
  await disk.flush();
  disk = gofastrDisk(store.reopen());
  const fd = disk.openSync("/open", O.O_RDONLY), out = new Uint8Array(10);
  disk.unlinkSync("/open");
  await disk.flush();
  disk.readSync(fd, out, 0, 10, 0);
  assert.equal(new TextDecoder().decode(out), "still here");
});

test("a file of any size removed while open can still be read", async () => {
  const store = gofastrMemoryStore(), size = 24 << 20;
  let disk = gofastrDisk(store);
  const made = disk.openSync("/open", O.O_RDWR | O.O_CREAT), piece = new Uint8Array(1 << 20);
  for (let at = 0; at < size; at += piece.length) disk.writeSync(made, piece.fill(at >> 20), 0, piece.length, at);
  await disk.flush();
  disk = gofastrDisk(store.reopen());
  const fd = disk.openSync("/open", O.O_RDONLY);
  disk.unlinkSync("/open");
  await disk.flush();
  for (let at = 0; at < size; at += piece.length) {
    assert.equal(disk.readSync(fd, piece, 0, piece.length, at), piece.length);
    assert.ok(piece.every((b) => b === at >> 20), `the piece at ${at}`);
  }
});

test("a change made while another is stored is stored as it was, after it", async () => {
  const store = gofastrMemoryStore(), disk = gofastrDisk(store);
  write(disk, "/a", "first");
  const first = disk.flush();
  write(disk, "/a", "second");
  const second = disk.flush();
  const fd = disk.openSync("/a", O.O_RDWR);
  disk.writeSync(fd, new TextEncoder().encode("third!"), 0, 6, 0);
  assert.equal(store.writes, 1);
  await first;
  await second;
  assert.equal(read(gofastrDisk(store.reopen()), "/a"), "second");
  await disk.flush();
  assert.equal(read(gofastrDisk(store.reopen()), "/a"), "third!");
});

test("an empty part of a file is stored as empty when it is written to while it waits", async () => {
  const store = gofastrMemoryStore(), disk = gofastrDisk(store);
  write(disk, "/a", "first");
  const first = disk.flush();
  const fd = disk.openSync("/sparse", O.O_RDWR | O.O_CREAT, 0o600);
  disk.ftruncateSync(fd, 20_000);
  const second = disk.flush();
  disk.writeSync(fd, new TextEncoder().encode("later"), 0, 5, 10_000);
  await first;
  await second;
  assert.equal(read(gofastrDisk(store.reopen()), "/sparse"), "\0".repeat(20_000));
});

test("a change waiting for one the store refuses is not stored", async () => {
  const store = gofastrMemoryStore(), failures = [];
  const disk = gofastrDisk(store, {onFail: (err) => failures.push(err.message)});
  write(disk, "/a", "kept");
  await disk.flush();
  store.failLater = new Error("quota");
  write(disk, "/a", "lost");
  const refused = disk.flush();
  write(disk, "/b", "made after it");
  const waiting = disk.flush();
  await assert.rejects(refused, /quota/);
  await assert.rejects(waiting, /quota/);
  assert.equal(failures.length, 1);
  const kept = gofastrDisk(store.reopen());
  assert.equal(read(kept, "/a"), "kept");
  assert.throws(() => kept.statSync("/b"), {code: "ENOENT"});
});

test("a write the store refuses stops every later one", async () => {
  const store = gofastrMemoryStore(), failures = [];
  const disk = gofastrDisk(store, {onFail: (err) => failures.push(err.message)});
  write(disk, "/a", "1");
  store.failWrites = new Error("quota");
  assert.throws(() => disk.flush(), /quota/);
  store.failWrites = null;
  assert.throws(() => write(disk, "/b", "2"), /quota/);
  assert.throws(() => disk.flush(), /quota/);
  assert.equal(failures.length, 1);
});
