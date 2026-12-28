// gotest.cjs runs a js/wasm test binary in Node with SQLite beside it:
//
//	GOOS=js GOARCH=wasm go test -exec "node $PWD/internal/wasmhost/js/gotest.cjs" ./sqlite/...
//
// SQLite's files are real ones. With GOFASTR_WASM_DISK=memory both SQLite and
// the test binary use gofastrDisk instead, over a store that checks each write.
"use strict";
const nodeFS = require("fs"), path = require("path"), {execFileSync} = require("child_process");

const node = process;
const root = node.env.GOROOT || execFileSync("go", ["env", "GOROOT"], {encoding: "utf8"}).trim();
const load = (name) => nodeFS.readFileSync(path.join(__dirname, name), "utf8");
const {disk, sqlite, memoryStore} = new Function(
  `${load("disk.js")}\n${load("sqlite.js")}\n${load("memstore.js")}
  return {disk: gofastrDisk, sqlite: gofastrSQLite, memoryStore: gofastrMemoryStore};`)();

let fs = nodeFS, commit = () => undefined, cwd = () => process.cwd();
if (node.env.GOFASTR_WASM_DISK === "memory") {
  fs = disk(memoryStore());
  commit = () => fs.flush();
  cwd = () => "/";
  globalThis.gofastrTestUnsaved = () => fs.flush() !== undefined;
  const output = {1: node.stdout, 2: node.stderr};
  const {write, writeSync} = fs;
  fs.write = (fd, buffer, offset, length, position, done) => {
    if (!output[fd]) return write(fd, buffer, offset, length, position, done);
    nodeFS.writeSync(fd, buffer, offset, length);
    done(null, length);
  };
  // Go prints a panic with this one.
  fs.writeSync = (fd, ...rest) => output[fd] ? nodeFS.writeSync(fd, ...rest) : writeSync(fd, ...rest);
  globalThis.process = Object.assign(Object.create(node), {cwd, getuid: () => 0, getgid: () => 0, geteuid: () => 0, getegid: () => 0});
}
globalThis.fs = fs;
globalThis.path ??= path;
globalThis.require = require;
globalThis.gofastrHost = {
  sqlite: sqlite(new WebAssembly.Module(nodeFS.readFileSync(path.join(__dirname, "../vendor/sqlite3.wasm"))), fs, {commit, cwd}),
};
require(path.join(root, "lib/wasm/wasm_exec.js"));

const passed = /^(GOCACHE|GOFLAGS|GOMODCACHE|GOPATH|GOROOT|GORACE|HOME|PATH|TMPDIR|TZ|(GOFASTR|TEST|PGTEST)_.*)$/;
const go = new Go();
go.argv = node.argv.slice(2);
go.env = Object.fromEntries(Object.entries(node.env).filter(([name]) => name !== "GOFASTR_AFFECTED_FILES" && passed.test(name)));
if (fs === nodeFS) {
  // SQLite follows no symbolic link here, and macOS keeps its files behind one.
  go.env.TMPDIR = nodeFS.realpathSync(go.env.TMPDIR || require("os").tmpdir());
} else {
  fs.mkdirSync("/stored"); // Nothing under /tmp reaches the store.
  go.env.TMPDIR = "/stored";
}
const exit = (code) => node.exit(code);
go.exit = exit;
WebAssembly.instantiate(nodeFS.readFileSync(node.argv[2]), go.importObject).then(({instance}) => {
  node.on("exit", (code) => {
    if (code === 0 && !go.exited) {
      go._pendingEvent = {id: 0};
      go._resume();
    }
  });
  return go.run(instance);
}).catch((err) => {
  console.error(err);
  exit(1);
});
