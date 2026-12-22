// gofastrBoot starts a GoFastr app in this JavaScript engine and returns once
// it serves. The app sees a file system, SQLite and gofastrHost, the object
// framework/internal/jshost takes requests from, on a global object of its own,
// so two apps in one engine do not meet.
//
// gofastrWasmExec is Go's wasm_exec.js, wrapped by the build in a function of
// that global object.
async function gofastrBoot({host, app, sqliteModule, store, env, address, overrides = {}, onStop = () => {}}) {
  const recent = [];
  const fs = gofastrDisk(store, {onFail: (err) => stop(err)});
  const partial = {1: "", 2: ""};
  const decoder = new TextDecoder();
  // slog starts a record with its level in these ways: the JSON handler, the
  // text handler, and the default one with log's standard flags. Any other
  // line on stderr, such as a panic, is an error.
  const level = /^(?:\{(?:"time":"[^"]*",)?"level":"(?=[\w+-]+",)|(?:time=\S+ )?level=(?=[\w+-]+ \w+=)|\d{4}\/\d\d\/\d\d \d\d:\d\d:\d\d (?=[\w+-]+ ))(DEBUG|INFO|WARN)\b/;
  const print = (fd, bytes) => {
    const lines = (partial[fd] + decoder.decode(bytes)).split("\n");
    partial[fd] = lines.pop();
    for (const line of lines) {
      recent.push(line);
      if (recent.length > 60) recent.shift();
      console[fd === 2 ? level.exec(line)?.[1].toLowerCase() || "error" : "log"](line);
    }
  };
  const {write, writeSync} = fs;
  fs.write = (fd, buffer, offset, length, position, done) => {
    if (fd !== 1 && fd !== 2) return write(fd, buffer, offset, length, position, done);
    print(fd, buffer.subarray(offset, offset + length));
    done(null, length);
  };
  fs.writeSync = (fd, buffer, ...at) => {
    if (fd !== 1 && fd !== 2) return writeSync(fd, buffer, ...at);
    print(fd, buffer);
    return buffer.length;
  };

  let go, stopped = null, serving, failBoot;
  const booted = new Promise((resolve, reject) => ([serving, failBoot] = [resolve, reject]));
  const rejecters = new Set();
  function stop(err) {
    if (stopped) return;
    stopped = err;
    failBoot(err);
    for (const reject of rejecters) reject(err);
    rejecters.clear();
    // Go runs only when a timer or a callback resumes it. A timer still set
    // would hold on to the whole app, and Go may set one before it next yields.
    go._resume = () => {
      for (const timer of go._scheduledTimeouts.values()) clearTimeout(timer);
    };
    queueMicrotask(go._resume);
    onStop(err);
  }

  let served = false;
  const own = {
    fs,
    process: {pid: 1, ppid: 0, cwd: () => "/", chdir: () => {}, umask: () => 0,
      getuid: () => 0, getgid: () => 0, geteuid: () => 0, getegid: () => 0, getgroups: () => []},
    path: {resolve: (...parts) => parts.join("/")},
    gofastrHost: {
      address,
      sqlite: gofastrSQLite(sqliteModule, fs, {commit: () => fs.flush()}),
      serve(handler) {
        if (served) return false;
        served = true;
        serving(handler);
        return true;
      },
    },
    ...overrides,
  };
  const scope = new Proxy(own, {
    get(target, name) {
      if (name in target) return target[name];
      const value = Reflect.get(globalThis, name, globalThis);
      return typeof value === "function" && /^[a-z]/.test(String(name)) ? value.bind(globalThis) : value;
    },
  });

  go = new (gofastrWasmExec(scope))();
  go.argv = ["app"];
  go.env = {HOME: "/", TMPDIR: "/tmp", GOFASTR_REPLICAS: "1", GOFASTR_DISK: "persistent", GOFASTR_SCALE_TO_ZERO: "true", ...env, GOFASTR_WASM_HOST: host};
  let code = 0;
  go.exit = (n) => (code = n);
  const {instance} = await WebAssembly.instantiate(app, go.importObject).then((r) => r.instance ? r : {instance: r});
  const tail = () => recent.slice(-12).join("\n");
  go.run(instance).then(
    () => stop(new Error(`the app exited with code ${code}\n${tail()}`)),
    (err) => stop(new Error(`the app crashed: ${err && err.message || err}\n${tail()}`)));
  const handler = await booted;

  // handle answers {method, url, headers, body, signal, remoteAddr} with
  // {status, headers, body, passOn, tell, csrf}, where body is a ReadableStream or
  // null. passOn says the app wants the server behind this host to answer in its
  // place, tell where to post how that ended, and csrf the token that server takes.
  function handle(request) {
    if (stopped) return Promise.reject(stopped);
    return new Promise((resolve, reject) => {
      rejecters.add(reject);
      const settle = (done) => (value) => (rejecters.delete(reject), done(value));
      handler(request, settle(resolve), settle(reject));
    }).then(({status, headers: all, read, close}) => {
      const [answer, tell, csrf] = ["answer", "tell", "csrf"].map((ask) => all.find(([name]) => name === "x-gofastr-" + ask)?.[1]);
      const headers = all.filter(([name]) => !["x-gofastr-answer", "x-gofastr-tell", "x-gofastr-csrf"].includes(name));
      const passOn = answer === "network";
      if (request.method === "HEAD" || status === 204 || status === 205 || status === 304) {
        close();
        return {status, headers, body: null, passOn, tell, csrf};
      }
      const body = new ReadableStream({
        pull: (stream) => new Promise((resolve, reject) => {
          rejecters.add(reject);
          const settle = (done) => (value) => (rejecters.delete(reject), done(value));
          read(settle((chunk) => {
            if (chunk) stream.enqueue(chunk);
            else stream.close();
            resolve();
          }), settle(reject));
        }),
        cancel: () => close(),
      });
      return {status, headers, body, passOn, tell, csrf};
    });
  }
  return {handle, fs, stopped: () => stopped};
}

// gofastrSecret returns the app secret kept in the app's own storage, made on
// the first boot, so sessions outlive the worker that signed them.
function gofastrSecret(kept, keep) {
  if (kept) return kept;
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  const secret = btoa(String.fromCharCode(...bytes));
  keep(secret);
  return secret;
}
