const lib = require(process.argv[2]);
const { fromVector } = lib;
const vecs = require('fs').readFileSync(0,'utf8').split('\n').filter(Boolean);
for (const v of vecs) {
  let out;
  try { const p = fromVector(v); const j = p?.createJsonSchema(); out = [j?.baseScore, (j?.baseSeverity ?? 'UNKNOWN').toUpperCase()]; }
  catch (e) { out = ['ERR', 'UNKNOWN'] }
  console.log(JSON.stringify([v, out[0], out[1]]));
}
