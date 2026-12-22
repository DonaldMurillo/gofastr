// node e2e/run.js [level...]: runs the level checks in order (all of them by default).
const fs = require('fs'), path = require('path');
const { finish, check } = require('./lib');
(async () => {
  const all = fs.readdirSync(__dirname).filter((f) => /^level\d+\.js$/.test(f)).map((f) => +f.match(/\d+/)[0]).sort((a, b) => a - b);
  const want = process.argv.slice(2).map(Number);
  for (const n of want.length ? want : all) {
    console.log(`\n== level ${n}`);
    try { await require(path.join(__dirname, `level${n}.js`))(); } catch (e) { check(`level ${n} ran to the end`, false, e.message); }
  }
  await finish();
})();
