// node e2e/run.js [level...]: builds once, then runs each level's checks in its own process.
const fs = require('fs'), path = require('path');
const { spawn } = require('child_process');
const { build, finish, check } = require('./lib');

const available = fs.readdirSync(__dirname).filter((f) => /^level\d+\.js$/.test(f)).map((f) => +f.match(/\d+/)[0]).sort((a, b) => a - b);

async function one(n) {
  try { await require(path.join(__dirname, `level${n}.js`))(); } catch (e) { check(`level ${n} ran to the end`, false, e.message); }
  await finish();
}

async function many(levels) {
  const queue = [...levels], out = {};
  let failed = false;
  const env = { ...process.env, FIELDOPS_BIN: build() };
  const worker = async () => {
    for (let n; (n = queue.shift()) !== undefined;) {
      out[n] = '';
      const p = spawn(process.execPath, [__filename, '--one', String(n)], { env });
      p.stdout.on('data', (d) => { out[n] += d; }); p.stderr.on('data', (d) => { out[n] += d; });
      if (await new Promise((r) => p.on('close', r))) failed = true;
    }
  };
  await Promise.all([worker(), worker(), worker()]);
  for (const n of levels) console.log(`\n== level ${n}\n${out[n]}`);
  process.exit(failed ? 1 : 0);
}

const args = process.argv.slice(2);
if (args[0] === '--one') one(+args[1]); else many(args.length ? args.map(Number) : available);
