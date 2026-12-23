// Node's own way out can wait for ever, so this notes the exit code and ends the process.
"use strict";
const {writeFileSync} = require("node:fs"), {isMainThread} = require("node:worker_threads"), {pathToFileURL} = require("node:url");
const file = process.env.WASMTEST_EXIT_CODE;
if (isMainThread && file) {
  delete process.env.WASMTEST_EXIT_CODE; // or a child Node would note its own
  const script = pathToFileURL(process.argv[1]);
  let early = ", before the script's top level was done";
  // Once Node has started the script itself, importing it waits for that same run.
  process.nextTick(() => import(script).then(() => { early = ""; }, () => {}));
  process.reallyExit = (code) => {
    writeFileSync(file, code + early);
    process.kill(process.pid, "SIGKILL");
  };
}
