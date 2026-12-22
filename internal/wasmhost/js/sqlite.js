// gofastrSQLite runs the official SQLite WebAssembly build over fs, an object
// with the synchronous half of Node's fs module, and gives Go's driver in
// sqlite/internal/wasmdriver one small call per statement step.
//
// commit is called after each statement that leaves no transaction open. It
// returns a promise when what was written is not stored yet.
function gofastrSQLite(module, fs, {commit = () => undefined, cwd = () => "/"} = {}) {
  const E = {EBADF: 8, EEXIST: 20, EINVAL: 28, EIO: 29, EISDIR: 31, ENOENT: 44, ENOSYS: 52, ENOTDIR: 54, ENOTEMPTY: 55, EACCES: 2, EROFS: 69, ENOSPC: 51};
  const ROW = 100, DONE = 101, TRANSIENT = -1, DQS_DML = 1013, DQS_DDL = 1014;
  const HEADER = 21, FLAG_DONE = 1, FLAG_PENDING = 2, FLAG_CHANGED = 4;
  const NULL = 0, INT = 1, FLOAT = 2, TEXT = 3, BLOB = 4;

  const memory = new WebAssembly.Memory({initial: 128, maximum: 32768});
  let heapBytes = new Uint8Array(memory.buffer), heapView = new DataView(memory.buffer);
  const heap = () => {
    if (heapBytes.buffer !== memory.buffer) {
      heapBytes = new Uint8Array(memory.buffer);
      heapView = new DataView(memory.buffer);
    }
    return heapBytes;
  };
  const view = () => (heap(), heapView);
  const decoder = new TextDecoder(), encoder = new TextEncoder();
  const cstring = (p) => {
    if (!p) return "";
    const h = heap();
    return decoder.decode(h.subarray(p, h.indexOf(0, p)));
  };

  const files = new Map();
  const absolute = (path) => path.startsWith("/") ? path : `${cwd().replace(/\/$/, "")}/${path}`;
  const guard = (call) => (...args) => {
    try {
      return call(...args) ?? 0;
    } catch (err) {
      return -(E[err.code] || E.EIO);
    }
  };
  // The wasi calls report a positive errno and the emscripten ones a negative.
  const wasi = (call) => (...args) => -guard(call)(...args);
  const file = (fd) => {
    const f = files.get(fd);
    if (!f) throw Object.assign(new Error("EBADF"), {code: "EBADF"});
    return f;
  };
  function writeStat(p, st) {
    const v = view();
    const time = (at, ms) => {
      v.setBigInt64(p + at, BigInt(Math.floor(ms / 1000)), true);
      v.setUint32(p + at + 8, Math.floor(ms % 1000) * 1e6, true);
    };
    [st.dev, st.mode, st.nlink, st.uid, st.gid, st.rdev].forEach((n, i) => v.setUint32(p + i * 4, n, true));
    v.setBigInt64(p + 24, BigInt(st.size), true);
    v.setInt32(p + 32, 4096, true);
    v.setInt32(p + 36, st.blocks, true);
    time(40, st.atimeMs);
    time(56, st.mtimeMs);
    time(72, st.ctimeMs);
    v.setBigInt64(p + 88, BigInt(st.ino), true);
  }
  function transfer(call) {
    return wasi((fd, iov, count, result) => {
      const f = file(fd);
      let total = 0;
      for (let i = 0; i < count; i++) {
        const v = view(), p = v.getUint32(iov + i * 8, true), length = v.getUint32(iov + i * 8 + 4, true);
        const n = length ? call(f.fd, heap(), p, length, f.position) : 0;
        f.position += n;
        total += n;
        if (n < length) break;
      }
      view().setUint32(result, total, true);
    });
  }

  const offsetMinutes = (date) => date.getTimezoneOffset();
  const midnight = (year, month, day) => {
    const d = new Date(0);
    d.setFullYear(year, month, day);
    d.setHours(0, 0, 0, 0);
    return d;
  };
  // The offsets of winter and summer, or the other way round.
  const yearOffsets = (year) => [0, 6].map((month) => offsetMinutes(midnight(year, month, 1)));
  const enosys = () => -E.ENOSYS;
  const env = {
    memory,
    __syscall_openat: guard((dir, path, flags, varargs) => {
      const known = [[1, "O_WRONLY"], [2, "O_RDWR"], [64, "O_CREAT"], [128, "O_EXCL"], [512, "O_TRUNC"], [1024, "O_APPEND"], [65536, "O_DIRECTORY"]];
      const native = known.reduce((all, [bit, name]) => flags & bit ? all | fs.constants[name] : all, 0);
      const fd = fs.openSync(absolute(cstring(path)), native, flags & 64 ? view().getUint32(varargs, true) : 0);
      files.set(fd, {fd, position: 0});
      return fd;
    }),
    __syscall_fstat64: guard((fd, p) => writeStat(p, fs.fstatSync(file(fd).fd))),
    __syscall_stat64: guard((path, p) => writeStat(p, fs.statSync(absolute(cstring(path))))),
    __syscall_lstat64: guard((path, p) => writeStat(p, fs.lstatSync(absolute(cstring(path))))),
    __syscall_newfstatat: guard((dir, path, p) => writeStat(p, fs.statSync(absolute(cstring(path))))),
    __syscall_faccessat: guard((dir, path) => void fs.statSync(absolute(cstring(path)))),
    __syscall_ftruncate64: guard((fd, size) => void fs.ftruncateSync(file(fd).fd, Number(size))),
    __syscall_unlinkat: guard((dir, path) => void fs.unlinkSync(absolute(cstring(path)))),
    __syscall_getcwd: guard((p, size) => {
      const path = encoder.encode(cwd() + "\0");
      if (path.length > size) return -E.EINVAL;
      heap().set(path, p);
      return path.length;
    }),
    __syscall_fcntl64: guard((fd, command) => {
      file(fd);
      return command === 0 ? -E.EINVAL : 0;
    }),
    __syscall_readlinkat: () => -E.EINVAL,
    __syscall_geteuid32: () => 1000,
    __syscall_fchmod: () => 0,
    __syscall_chmod: () => 0,
    __syscall_fchown32: () => 0,
    __syscall_utimensat: () => 0,
    __syscall_ioctl: enosys,
    __syscall_mkdirat: enosys,
    __syscall_rmdir: enosys,
    _mmap_js: enosys,
    _munmap_js: enosys,
    _tzset_js(zone, daylight, standardName, summerName) {
      const offsets = yearOffsets(new Date().getFullYear());
      const name = (minutes) => {
        const abs = Math.abs(minutes), two = (n) => String(n).padStart(2, "0");
        return encoder.encode(`UTC${minutes > 0 ? "-" : "+"}${two(Math.floor(abs / 60))}${two(abs % 60)}\0`);
      };
      view().setInt32(zone, Math.max(...offsets) * 60, true);
      view().setInt32(daylight, Number(offsets[0] !== offsets[1]), true);
      heap().set(name(Math.max(...offsets)), standardName);
      heap().set(name(Math.min(...offsets)), summerName);
    },
    _localtime_js(seconds, p) {
      const d = new Date(Number(seconds) * 1000);
      if (isNaN(d.getTime())) return 1;
      const year = d.getFullYear();
      const day = Math.round((midnight(year, d.getMonth(), d.getDate()) - midnight(year, 0, 1)) / 86400000);
      const offsets = yearOffsets(year);
      const summer = offsets[0] !== offsets[1] && offsetMinutes(d) === Math.min(...offsets);
      [d.getSeconds(), d.getMinutes(), d.getHours(), d.getDate(), d.getMonth(), year - 1900, d.getDay(), day, Number(summer), -offsetMinutes(d) * 60]
        .forEach((n, i) => view().setInt32(p + i * 4, n, true));
      return 0;
    },
    emscripten_date_now: () => Date.now(),
    emscripten_get_now: () => performance.now(),
    emscripten_get_heap_max: () => 0x80000000,
    emscripten_resize_heap(size) {
      size >>>= 0;
      const have = memory.buffer.byteLength;
      if (size > 0x80000000) return 0;
      try {
        memory.grow(Math.ceil((Math.max(size, have * 1.2) - have) / 65536));
        return 1;
      } catch {
        return 0;
      }
    },
  };
  const wasiImports = {
    fd_close: wasi((fd) => {
      fs.closeSync(file(fd).fd);
      files.delete(fd);
    }),
    fd_read: transfer((...args) => fs.readSync(...args)),
    fd_write: transfer((...args) => fs.writeSync(...args)),
    fd_seek: wasi((fd, offset, whence, result) => {
      const f = file(fd);
      const from = whence === 0 ? 0 : whence === 1 ? f.position : fs.fstatSync(f.fd).size;
      const position = from + Number(offset);
      if (position < 0) return -E.EINVAL;
      f.position = position;
      view().setBigInt64(result, BigInt(position), true);
    }),
    fd_sync: () => 0,
    fd_fdstat_get: () => 0,
    environ_sizes_get(count, size) {
      view().setUint32(count, 0, true);
      view().setUint32(size, 0, true);
      return 0;
    },
    environ_get: () => 0,
    clock_time_get(clock, precision, p) {
      const ms = clock === 0 ? Date.now() : performance.now();
      view().setBigUint64(p, BigInt(Math.round(ms * 1e6)), true);
      return 0;
    },
  };

  const sq = new WebAssembly.Instance(module, {env, wasi_snapshot_preview1: wasiImports}).exports;
  sq.__wasm_call_ctors();
  if (sq.sqlite3_initialize() !== 0) throw new Error("SQLite did not start");

  function alloc(size) {
    const p = sq.sqlite3_malloc(Math.max(size, 1));
    if (!p) throw Object.assign(new Error("out of memory (7)"), {code: 7});
    return p;
  }
  // withBytes runs call with data copied into SQLite's memory and frees it.
  function withBytes(data, call) {
    const p = alloc(data.length + 1);
    heap().set(data, p);
    heap()[p + data.length] = 0;
    try {
      return call(p);
    } finally {
      sq.sqlite3_free(p);
    }
  }
  const cell = alloc(8);
  const extended = 1;

  // final is true of a transaction that has only read: the lock it wants to
  // write is held by one that waits for it, so SQLite does not wait either.
  function problem(db, rc) {
    const text = cstring(sq.sqlite3_errstr(rc)), detail = db ? cstring(sq.sqlite3_errmsg(db)) : text;
    const busy = rc === 5 ? " (SQLITE_BUSY)" : "";
    return Object.assign(new Error((detail === text ? text : `${text}: ${detail}`) + ` (${rc})${busy}`),
      {code: rc, final: !!db && sq.sqlite3_txn_state(db, 0) === 1});
  }
  function raise(db, rc) {
    throw problem(db, rc);
  }

  const statements = new Map();
  let out = new Uint8Array(1 << 16), outView = new DataView(out.buffer), used = 0;
  function reserve(n) {
    if (used + n <= out.length) return;
    const bigger = new Uint8Array(Math.max(out.length * 2, used + n));
    bigger.set(out.subarray(0, used));
    out = bigger;
    outView = new DataView(out.buffer);
  }
  function putBytes(p, length) {
    reserve(4 + length);
    outView.setUint32(used, length, true);
    used += 4;
    if (length) out.set(heap().subarray(p, p + length), used);
    used += length;
  }
  function putString(p) {
    putBytes(p, p ? heap().indexOf(0, p) - p : 0);
  }
  function putRow(stmt, columns) {
    for (let i = 0; i < columns; i++) {
      reserve(9);
      const type = sq.sqlite3_column_type(stmt, i);
      if (type === 1) {
        outView.setUint8(used, INT);
        outView.setBigInt64(used + 1, sq.sqlite3_column_int64(stmt, i), true);
        used += 9;
      } else if (type === 2) {
        outView.setUint8(used, FLOAT);
        outView.setFloat64(used + 1, sq.sqlite3_column_double(stmt, i), true);
        used += 9;
      } else if (type === 5) {
        outView.setUint8(used++, NULL);
      } else {
        const text = type === 3;
        outView.setUint8(used++, text ? TEXT : BLOB);
        const p = text ? sq.sqlite3_column_text(stmt, i) : sq.sqlite3_column_blob(stmt, i);
        putBytes(p, sq.sqlite3_column_bytes(stmt, i));
      }
    }
  }

  function fail(s) {
    const {failure} = s;
    s.failure = null;
    if (failure) throw failure;
  }
  const stored = (db) => sq.sqlite3_get_autocommit(db) ? commit() : undefined;

  const api = {
    open(name, flags, vfs) {
      const code = withBytes(encoder.encode(name), (n) => withBytes(encoder.encode(vfs), (v) =>
        sq.sqlite3_open_v2(n, cell, flags, vfs ? v : 0)));
      const db = view().getUint32(cell, true);
      if (code) {
        try {
          raise(db, code);
        } finally {
          sq.sqlite3_close_v2(db);
        }
      }
      sq.sqlite3_extended_result_codes(db, extended);
      // "text" that names no column is a string, as in the native driver.
      for (const setting of [DQS_DML, DQS_DDL]) sq.sqlite3__wasm_db_config_ip(db, setting, 1, 0);
      return db;
    },
    // close returns the promise of the commit it causes: the last connection
    // out of a WAL database moves the log into the database file.
    close(db) {
      for (const [stmt, s] of statements) if (s.db === db) api.finalize(stmt);
      const code = sq.sqlite3_close_v2(db);
      if (code) raise(0, code);
      return commit();
    },
    // prepare compiles the first statement of sql from byte offset at. The
    // answer is statement, offset of the next one and what describe returns.
    prepare(db, sql, at) {
      return withBytes(sql, (p) => {
        const code = sq.sqlite3_prepare_v2(db, p + at, sql.length - at + 1, cell, cell + 4);
        // Preparing PRAGMA busy_timeout sets it, and SQLite would then wait on
        // the thread the holder of the lock needs.
        sq.sqlite3_busy_timeout(db, 0);
        if (code) raise(db, code);
        const stmt = view().getUint32(cell, true), tail = view().getUint32(cell + 4, true) - p;
        if (stmt) statements.set(stmt, {db, columns: sq.sqlite3_column_count(stmt), compiled: 0, failure: null, running: false});
        used = 0;
        reserve(8);
        outView.setUint32(0, stmt, true);
        outView.setUint32(4, tail, true);
        used = 8;
        if (stmt) describe(stmt);
        return out.subarray(0, used);
      });
    },
    describe(stmt) {
      used = 0;
      describe(stmt);
      return out.subarray(0, used);
    },
    bind(stmt, args) {
      const {db} = statements.get(stmt);
      sq.sqlite3_reset(stmt);
      sq.sqlite3_clear_bindings(stmt);
      withBytes(args, (p) => {
        const v = new DataView(args.buffer, args.byteOffset, args.byteLength);
        for (let at = 0, i = 1; at < args.length; i++) {
          const type = args[at++];
          let code = 0;
          if (type === INT) {
            code = sq.sqlite3_bind_int64(stmt, i, v.getBigInt64(at, true));
            at += 8;
          } else if (type === FLOAT) {
            code = sq.sqlite3_bind_double(stmt, i, v.getFloat64(at, true));
            at += 8;
          } else if (type !== NULL) {
            const length = v.getUint32(at, true);
            at += 4;
            code = type === TEXT ? sq.sqlite3_bind_text(stmt, i, p + at, length, TRANSIENT)
              : sq.sqlite3_bind_blob(stmt, i, p + at, length, TRANSIENT);
            at += length;
          }
          if (code) raise(db, code);
        }
      });
    },
    // step runs the statement for at most rows rows. The answer starts with
    // flags, the row count, changes and the last insert id; the rows follow.
    // Whether it answers or throws, api.pending is the promise of what the
    // statement committed: INSERT OR FAIL keeps the rows before the failure.
    step(stmt, rows, bytes) {
      const s = statements.get(stmt);
      api.pending = undefined;
      fail(s);
      let count = 0, flags = 0;
      used = HEADER;
      while (count < rows && used < bytes) {
        const code = sq.sqlite3_step(stmt);
        if (code === ROW) {
          if (!s.running) {
            s.running = true;
            const columns = sq.sqlite3_column_count(stmt), compiled = sq.sqlite3_stmt_status(stmt, 5, 0);
            if (columns !== s.columns || compiled !== s.compiled) flags |= FLAG_CHANGED;
            s.columns = columns;
            s.compiled = compiled;
          }
          putRow(stmt, s.columns);
          count++;
          continue;
        }
        s.running = false;
        if (code === DONE) {
          flags |= FLAG_DONE;
          outView.setBigInt64(5, sq.sqlite3_changes64(s.db), true);
          outView.setBigInt64(13, sq.sqlite3_last_insert_rowid(s.db), true);
        } else {
          s.failure = problem(s.db, code);
        }
        sq.sqlite3_reset(stmt);
        if ((api.pending = stored(s.db))) flags |= FLAG_PENDING;
        break;
      }
      if (!count) fail(s);
      outView.setUint8(0, flags);
      outView.setUint32(1, count, true);
      return out.subarray(0, used);
    },
    // reset ends a statement read part way, which commits what it wrote. It
    // sets api.pending as step does, and throws if that commit fails. A row
    // step read ahead and nobody asked for may fail in silence.
    reset(stmt) {
      const s = statements.get(stmt), code = sq.sqlite3_reset(stmt);
      if (code) s.failure = problem(s.db, code);
      else if (sq.sqlite3_stmt_readonly(stmt)) s.failure = null;
      s.running = false;
      api.pending = stored(s.db);
      fail(s);
    },
    finalize(stmt) {
      statements.delete(stmt);
      sq.sqlite3_finalize(stmt);
    },
    inTransaction: (db) => !sq.sqlite3_get_autocommit(db),
    pending: undefined,
  };

  function describe(stmt) {
    const columns = sq.sqlite3_column_count(stmt), params = sq.sqlite3_bind_parameter_count(stmt);
    reserve(8);
    outView.setUint32(used, columns, true);
    outView.setUint32(used + 4, params, true);
    used += 8;
    for (let i = 0; i < columns; i++) {
      putString(sq.sqlite3_column_name(stmt, i));
      putString(sq.sqlite3_column_decltype(stmt, i));
    }
    for (let i = 1; i <= params; i++) putString(sq.sqlite3_bind_parameter_name(stmt, i));
  }
  return api;
}
