// Node's own way out can wait for ever, so this notes the exit code and ends the process.
"use strict";
const {writeFileSync} = require("node:fs"), {isMainThread} = require("node:worker_threads");
const file = process.env.WASMTEST_EXIT_CODE;
if (isMainThread && file) {
  delete process.env.WASMTEST_EXIT_CODE; // or a child Node would note its own
  process.reallyExit = (code) => {
    writeFileSync(file, String(code));
    process.kill(process.pid, "SIGKILL");
  };
}
