// Test-only: makes Date (and so the Go wasm clock, which reads Date.now)
// start at FAKE_NOW, an ISO time, and run on from there. smoke.sh loads it
// when FAKE_NOW is set: FAKE_NOW=2026-12-09T00:05:00+02:00 web/demo/smoke.sh
const target = Date.parse(process.env.FAKE_NOW ?? "");
if (!Number.isNaN(target)) {
  const RealDate = Date;
  const off = target - RealDate.now();
  globalThis.Date = class extends RealDate {
    constructor(...a) {
      if (a.length === 0) super(RealDate.now() + off);
      else super(...a);
    }
    static now() {
      return RealDate.now() + off;
    }
  };
}
