// Node's own way out can wait for ever, so this notes the exit code and ends the process.
"use strict";
const {writeFileSync} = require("node:fs"), {isMainThread} = require("node:worker_threads");
if (isMainThread) {
  process.reallyExit = (code) => {
    writeFileSync(process.env.WASMTEST_EXIT_CODE, String(code));
    process.kill(process.pid, "SIGKILL");
  };
}
