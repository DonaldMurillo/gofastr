// Node's own way out can wait for ever, so this notes the exit code and ends the process.
"use strict";
const {writeFileSync} = require("node:fs"), {isMainThread} = require("node:worker_threads"), {pathToFileURL} = require("node:url");
const file = process.env.WASMTEST_EXIT_CODE;
if (isMainThread && file) {
  delete process.env.WASMTEST_EXIT_CODE; // or a child Node would note its own
  let early = ", before the script's top level was done";
  import(pathToFileURL(process.argv[1])).then(() => { early = ""; }, () => {}); // the script itself, which Node loads once
  process.reallyExit = (code) => {
    writeFileSync(file, code + early);
    process.kill(process.pid, "SIGKILL");
  };
}
