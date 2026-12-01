// Writes vectors.jsonl from the "fractional-index" npm package:
//   node gen.js /path/to/fractional-index/index.js > vectors.jsonl
// Each line is a JSON array [a, b, result].
const fi = require(process.argv[2]);
let seed = 42;
const rnd = (n) => ((seed = (seed * 1103515245 + 12345) % 2147483648) % n);
const keys = [];
let prev = null;
for (let i = 0; i < 100; i++) {
  const k = fi(prev, null);
  console.log(JSON.stringify([prev ?? "", "", k]));
  keys.push(k);
  prev = k;
}
let next = null;
for (let i = 0; i < 100; i++) {
  const k = fi(null, next ?? keys[0]);
  console.log(JSON.stringify(["", next ?? keys[0], k]));
  next = k;
}
for (let i = 0; i < 600; i++) {
  keys.sort();
  const j = rnd(keys.length - 1);
  const a = keys[j], b = keys[j + 1];
  if (a === b) continue;
  const k = fi(a, b);
  console.log(JSON.stringify([a, b, k]));
  keys.push(k);
}
