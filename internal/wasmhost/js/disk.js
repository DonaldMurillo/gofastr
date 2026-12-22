// gofastrDisk is the file system of a GoFastr app compiled to WebAssembly.
// Files are held as 8 KiB sectors and written through a store: IndexedDB in a
// browser, Durable Object storage on Cloudflare. It has the shape of Node's fs
// module, which both Go's syscall package and sqlite.js call.
//
// A store is {files, sectorSync?, write(change)}. files lists what is stored:
// {id, path, dir, size, mode, mtime, sectors?}. sectorSync(id, i) reads one
// sector on demand when the list came without sectors. write stores one
// change, all of it or none, and returns a promise when it is not done yet.
const GOFASTR_SECTOR = 8192;
const GOFASTR_CLEAN_LIMIT = 16 * 1024 * 1024 / GOFASTR_SECTOR;

function gofastrDisk(store, {onFail = () => {}, now = Date.now} = {}) {
  const constants = {O_WRONLY: 1, O_RDWR: 2, O_CREAT: 64, O_EXCL: 128, O_TRUNC: 512, O_APPEND: 1024, O_DIRECTORY: 65536};
  const S_IFDIR = 0o040000, S_IFREG = 0o100000;
  const nodes = new Map();
  const fds = new Map();
  const changed = new Set();
  const dropped = new Set();
  let nextID = 1, nextFD = 10, clean = 0;
  let failed = null, writing = null;

  const fail = (code, path) => Object.assign(new Error(path ? `${code}: ${path}` : code), {code});
  const dirNode = (path, mode = 0o777, mtime = now()) =>
    ({id: nextID++, path, dir: true, size: 0, mode, mtime, sectors: new Map(), dirty: new Set(), stored: 0});

  for (const f of store.files) {
    const sectors = f.sectors || new Map();
    nodes.set(f.path, {id: f.id, path: f.path, dir: !!f.dir, size: f.size, mode: f.mode, mtime: f.mtime,
      sectors, dirty: new Set(), stored: Math.ceil(f.size / GOFASTR_SECTOR), saved: true});
    nextID = Math.max(nextID, f.id + 1);
  }
  for (const path of ["/", "/tmp"]) if (!nodes.has(path)) nodes.set(path, dirNode(path));

  const temporary = (path) => path === "/" || path === "/tmp" || path.startsWith("/tmp/");

  function resolve(path) {
    const out = [];
    for (const part of String(path).split("/")) {
      if (part === "..") out.pop();
      else if (part && part !== ".") out.push(part);
    }
    return "/" + out.join("/");
  }
  const parentOf = (path) => path.slice(0, path.lastIndexOf("/")) || "/";

  function lookup(path) {
    const full = resolve(path);
    const node = nodes.get(full);
    if (node) return node;
    for (let up = parentOf(full); up !== "/"; up = parentOf(up)) {
      const above = nodes.get(up);
      if (above && !above.dir) throw fail("ENOTDIR", full);
    }
    throw fail("ENOENT", full);
  }
  function requireParent(full) {
    const parent = lookup(parentOf(full));
    if (!parent.dir) throw fail("ENOTDIR", full);
  }
  function openFile(fd) {
    const h = fds.get(fd);
    if (!h) throw fail("EBADF");
    return h;
  }
  function touch(node) {
    if (!node.gone && !temporary(node.path)) changed.add(node);
    else changed.delete(node);
  }
  function drop(node) {
    nodes.delete(node.path); // Before its sectors are read, or evictClean takes them again.
    if (store.sectorSync && [...fds.values()].some((h) => h.node === node)) {
      for (let i = 0; i < node.stored; i++) sector(node, i);
    }
    changed.delete(node);
    node.gone = true;
    if (node.saved) dropped.add(node.id);
  }

  function evictClean() {
    for (const node of nodes.values()) {
      if (temporary(node.path)) continue;
      for (const i of node.sectors.keys()) {
        if (i < node.stored && !node.dirty.has(i)) node.sectors.delete(i);
      }
    }
    clean = 0;
  }
  function sector(node, i) {
    let data = node.sectors.get(i);
    if (data || i >= node.stored || !store.sectorSync) return data;
    data = store.sectorSync(node.id, i);
    if (!data) throw fail("EIO", node.path);
    if (++clean > GOFASTR_CLEAN_LIMIT) evictClean();
    node.sectors.set(i, data);
    return data;
  }

  function readAt(node, out, position) {
    const length = Math.max(0, Math.min(out.length, node.size - position));
    for (let done = 0; done < length;) {
      const i = Math.floor((position + done) / GOFASTR_SECTOR), at = (position + done) % GOFASTR_SECTOR;
      const n = Math.min(GOFASTR_SECTOR - at, length - done);
      const data = sector(node, i);
      if (data) out.set(data.subarray(at, at + n), done);
      else out.fill(0, done, done + n);
      done += n;
    }
    return length;
  }
  function writeAt(node, data, position) {
    for (let done = 0; done < data.length;) {
      const i = Math.floor((position + done) / GOFASTR_SECTOR), at = (position + done) % GOFASTR_SECTOR;
      const n = Math.min(GOFASTR_SECTOR - at, data.length - done);
      let target = n === GOFASTR_SECTOR ? node.sectors.get(i) : sector(node, i);
      if (!target) node.sectors.set(i, target = new Uint8Array(GOFASTR_SECTOR));
      target.set(data.subarray(done, done + n), at);
      node.dirty.add(i);
      done += n;
    }
    node.size = Math.max(node.size, position + data.length);
    node.mtime = now();
    touch(node);
    return data.length;
  }
  function resize(node, size) {
    if (node.dir) throw fail("EISDIR", node.path);
    if (size < node.size) {
      const keep = Math.ceil(size / GOFASTR_SECTOR);
      if (size % GOFASTR_SECTOR) {
        const last = sector(node, keep - 1);
        if (last) {
          last.fill(0, size % GOFASTR_SECTOR);
          node.dirty.add(keep - 1);
        }
      }
      for (const i of node.sectors.keys()) if (i >= keep) node.sectors.delete(i);
      for (const i of node.dirty) if (i >= keep) node.dirty.delete(i);
      node.stored = Math.min(node.stored, keep);
      node.shrunk = true;
    }
    node.size = size;
    node.mtime = now();
    touch(node);
  }

  function stat(node) {
    return {dev: 1, ino: node.id, mode: node.mode | (node.dir ? S_IFDIR : S_IFREG), nlink: 1, uid: 0, gid: 0, rdev: 0,
      size: node.size, blksize: 4096, blocks: Math.ceil(node.size / 512),
      atimeMs: node.mtime, mtimeMs: node.mtime, ctimeMs: node.mtime, isDirectory: () => node.dir};
  }

  // flush hands every change since the last flush to the store as one unit, the
  // next one only once the store has the last: it was made on top of it. It
  // returns a promise while anything handed over is still being written.
  function flush() {
    if (failed) throw failed;
    if (!changed.size && !dropped.size) return writing || undefined;
    const files = [], last = writing;
    for (const node of changed) {
      const sectors = [];
      for (const i of node.dirty) sectors.push([i, last ? node.sectors.get(i).slice() : node.sectors.get(i)]);
      const keep = Math.ceil(node.size / GOFASTR_SECTOR);
      files.push({id: node.id, path: node.path, dir: node.dir, size: node.size, mode: node.mode, mtime: node.mtime,
        sectors, keep: node.shrunk ? keep : undefined});
      for (let i = node.stored; i < keep; i++) {
        if (!node.sectors.has(i)) {
          const zero = new Uint8Array(GOFASTR_SECTOR);
          node.sectors.set(i, zero);
          sectors.push([i, last ? zero.slice() : zero]);
        }
      }
      clean += node.dirty.size;
      node.dirty.clear();
      node.stored = keep;
      node.shrunk = false;
      node.saved = true;
    }
    const change = {files, dropped: [...dropped]};
    changed.clear();
    dropped.clear();
    const broke = (err) => {
      if (!failed) {
        failed = Object.assign(new Error(`saving the app's files failed, so it stopped: ${err && err.message || err}`), {code: "EIO"});
        onFail(failed);
      }
      throw failed;
    };
    let pending;
    try {
      pending = last ? last.then(() => store.write(change)) : store.write(change);
    } catch (err) {
      broke(err);
    }
    if (store.sectorSync && clean > GOFASTR_CLEAN_LIMIT) evictClean();
    if (!pending) return undefined;
    const mine = pending.then(() => {
      if (writing === mine) writing = null;
      if (failed) throw failed;
    }, broke);
    mine.catch(() => {});
    writing = mine;
    return mine;
  }

  const sync = {
    open(path, flags, mode = 0o666) {
      const full = resolve(path);
      let node = nodes.get(full);
      if (node && flags & constants.O_CREAT && flags & constants.O_EXCL) throw fail("EEXIST", full);
      if (!node && !(flags & constants.O_CREAT)) lookup(full);
      if (node && !node.dir && flags & constants.O_DIRECTORY) throw fail("ENOTDIR", full);
      if (node && node.dir && flags & 3) throw fail("EISDIR", full);
      if (!node) {
        requireParent(full);
        node = Object.assign(dirNode(full, mode & 0o777), {dir: false});
        nodes.set(full, node);
        touch(node);
      }
      if (flags & constants.O_TRUNC && !node.dir) resize(node, 0);
      const fd = nextFD++;
      fds.set(fd, {node, flags, position: 0});
      return fd;
    },
    close(fd) {
      openFile(fd);
      fds.delete(fd);
    },
    read(fd, buffer, offset, length, position) {
      const h = openFile(fd);
      if (h.node.dir) throw fail("EISDIR", h.node.path);
      const n = readAt(h.node, buffer.subarray(offset, offset + length), position ?? h.position);
      if (position === null || position === undefined) h.position += n;
      return n;
    },
    write(fd, buffer, offset, length, position) {
      const h = openFile(fd);
      if (!(h.flags & 3)) throw fail("EBADF", h.node.path);
      if (failed) throw failed;
      const at = h.flags & constants.O_APPEND ? h.node.size : position ?? h.position;
      const n = writeAt(h.node, buffer.subarray(offset, offset + length), at);
      if (position === null || position === undefined) h.position = at + n;
      return n;
    },
    fstat: (fd) => stat(openFile(fd).node),
    stat: (path) => stat(lookup(path)),
    lstat: (path) => stat(lookup(path)),
    ftruncate: (fd, size) => resize(openFile(fd).node, size),
    truncate: (path, size) => resize(lookup(path), size),
    unlink(path) {
      const node = lookup(path);
      if (node.dir) throw fail("EISDIR", node.path);
      drop(node);
    },
    mkdir(path, mode = 0o777) {
      const full = resolve(path);
      if (nodes.has(full)) throw fail("EEXIST", full);
      requireParent(full);
      const node = dirNode(full, mode & 0o777);
      nodes.set(full, node);
      touch(node);
    },
    rmdir(path) {
      const node = lookup(path);
      if (!node.dir) throw fail("ENOTDIR", node.path);
      if (sync.readdir(node.path).length) throw fail("ENOTEMPTY", node.path);
      drop(node);
    },
    readdir(path) {
      const node = lookup(path);
      if (!node.dir) throw fail("ENOTDIR", node.path);
      const prefix = node.path === "/" ? "/" : node.path + "/";
      return [...nodes.keys()].filter((p) => p !== "/" && p.startsWith(prefix) && !p.slice(prefix.length).includes("/"))
        .map((p) => p.slice(prefix.length));
    },
    rename(from, to) {
      const full = resolve(to);
      requireParent(resolve(from));
      requireParent(full);
      const node = lookup(from);
      if (full === node.path) return;
      if (full.startsWith(node.path + "/")) throw fail("EINVAL", full);
      if (node.path.startsWith(full + "/")) throw fail("ENOTEMPTY", full);
      const prefix = node.path + "/";
      const moving = [node, ...[...nodes.values()].filter((n) => n.path.startsWith(prefix))];
      if (temporary(full) && moving.some((n) => n.saved)) throw fail("EXDEV", full);
      const old = nodes.get(full);
      if (old) {
        if (old.dir !== node.dir) throw fail(old.dir ? "EISDIR" : "ENOTDIR", full);
        if (old.dir && sync.readdir(full).length) throw fail("ENOTEMPTY", full);
        drop(old);
      }
      const base = node.path.length;
      for (const n of moving) {
        nodes.delete(n.path);
        n.path = full + n.path.slice(base);
        nodes.set(n.path, n);
        touch(n);
      }
    },
    chmod(path, mode) {
      const node = lookup(path);
      node.mode = mode & 0o777;
      touch(node);
    },
    fchmod(fd, mode) {
      const node = openFile(fd).node;
      node.mode = mode & 0o777;
      touch(node);
    },
    utimes(path, atime, mtime) {
      const node = lookup(path);
      node.mtime = mtime * 1000;
      touch(node);
    },
    readlink(path) {
      throw fail("EINVAL", lookup(path).path);
    },
    link(path, to) {
      throw fail("ENOSYS", to);
    },
    symlink(path, to) {
      throw fail("ENOSYS", to);
    },
    chown: (path) => void lookup(path),
    lchown: (path) => void lookup(path),
    fchown: (fd) => void openFile(fd),
    fsync: (fd) => void openFile(fd),
  };

  const saves = new Set(["close", "fsync", "rename", "unlink", "mkdir", "rmdir", "truncate", "chmod", "fchmod", "utimes"]);
  const fs = {constants, flush, changed: () => changed.size > 0 || dropped.size > 0};
  for (const [name, call] of Object.entries(sync)) {
    fs[name + "Sync"] = call;
    fs[name] = (...args) => {
      const done = args.pop();
      let result, pending;
      try {
        result = call(...args);
        if (saves.has(name)) pending = flush();
      } catch (err) {
        done(err.code ? err : Object.assign(err, {code: "EIO"}));
        return;
      }
      if (pending) pending.then(() => done(null, result), (err) => done(err));
      else done(null, result);
    };
  }
  return fs;
}
