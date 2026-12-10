// Time machine helpers (data/timemachine.ts): the API path, field labels, the then-vs-now rows and the
// datetime-local round trip in the site's zone (TZ=Asia/Jerusalem in the test script).
import { test } from "node:test";
import assert from "node:assert/strict";
import { diffRows, fieldLabel, fromLocalInput, timeMachinePath, toLocalInput } from "../src/data/timemachine.ts";

test("path escapes names but keeps vcenter/name apart", () => {
  assert.equal(timeMachinePath("vm", "vc 1/db#1", "2026-12-08T03:12:00+02:00"), "/api/timemachine/vm/vc%201/db%231?at=2026-12-08T03%3A12%3A00%2B02%3A00");
  assert.equal(timeMachinePath("lun", "naa.6000", "x"), "/api/timemachine/lun/naa.6000?at=x");
});

test("field labels", () => {
  assert.equal(fieldLabel("host"), "ESXi host");
  assert.equal(fieldLabel("login 20:00:00:25:b5:00:43:00"), "HBA 20:00:00:25:b5:00:43:00 switch port");
  assert.equal(fieldLabel("odd"), "odd");
});

test("diff rows list changed fields and objects that came or went", () => {
  const rows = diffRows({ Sections: [
    { Kind: "vm", Key: "vc/a", Title: "VM a", ThenExists: true, NowExists: true, Fields: [
      { Field: "host", Then: "esx1", Now: "esx2", Changed: true }, { Field: "cluster", Then: "c", Now: "c", Changed: false }] },
    { Kind: "lun", Key: "naa.1", Title: "Device naa.1", ThenExists: false, NowExists: true, Fields: [{ Field: "size", Then: "", Now: "1 TB", Changed: true }] },
    { Kind: "lun", Key: "naa.2", Title: "Device naa.2", ThenExists: true, NowExists: true, Fields: [{ Field: "storage groups", Then: "SG_A", Now: "", Changed: true, Unsure: "a – b" }] },
  ] });
  assert.deepEqual(rows, [
    { object: "VM a", field: "ESXi host", then: "esx1", now: "esx2", unsure: undefined },
    { object: "Device naa.1", field: "Exists", then: "no", now: "yes" },
    { object: "Device naa.2", field: "Storage groups", then: "SG_A", now: "none", unsure: "a – b" },
  ]);
});

test("datetime-local round trip keeps the local offset, DST included", () => {
  assert.equal(fromLocalInput("2026-12-08T03:12"), "2026-12-08T03:12:00+02:00");
  assert.equal(fromLocalInput("2026-07-01T23:30"), "2026-07-01T23:30:00+03:00");
  assert.equal(fromLocalInput("bad"), "");
  assert.equal(toLocalInput(new Date("2026-12-08T01:12:00Z")), "2026-12-08T03:12");
});
