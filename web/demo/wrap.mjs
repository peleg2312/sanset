// Wraps a gzipped file in the custom section "sanset" of an otherwise empty
// WebAssembly module, so a static host that serves only known types (.wasm)
// can serve it. worker.js unwraps it with WebAssembly.Module.customSections.
//   node wrap.mjs in.gz out.wasm
import fs from "node:fs";
const [, , input, output] = process.argv;
const leb = (n) => {
  const out = [];
  do {
    let b = n & 0x7f;
    n = Math.floor(n / 128);
    if (n) b |= 0x80;
    out.push(b);
  } while (n);
  return Buffer.from(out);
};
const payload = fs.readFileSync(input);
const name = Buffer.from("sanset");
const body = Buffer.concat([leb(name.length), name, payload]);
fs.writeFileSync(output, Buffer.concat([Buffer.from([0, 0x61, 0x73, 0x6d, 1, 0, 0, 0, 0]), leb(body.length), body]));
