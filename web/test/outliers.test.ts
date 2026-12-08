// Odd one out with nothing standing out: name only what was compared and is configured.
import { test } from "node:test";
import assert from "node:assert/strict";
import { inLineText } from "../src/outliers.ts";

const all = { VMware: true, Aria: true, PowerMax: true, PowerFlex: true, NetApp: true, MDS: true, UCS: true, OpenShift: true };

test("every compared kind is named", () => {
  assert.equal(inLineText({ "host-storage": 40, "fe-port": 24, sds: 20, "hba-crc": 2540 }, all), "Every host, front-end port, SDS and HBA is in line with its peers.");
});

test("no PowerMax and no PowerFlex: no front-end ports or SDSs", () => {
  const p = { ...all, PowerMax: false, PowerFlex: false };
  assert.equal(inLineText({ "host-storage": 40, "fe-port": 0, sds: 0, "hba-util": 10 }, p), "Every host and HBA is in line with its peers.");
  // a stale count for an absent source is not shown either
  assert.equal(inLineText({ "host-storage": 40, sds: 3 }, p), "Every host is in line with its peers.");
});

test("nothing compared", () => {
  assert.equal(inLineText({}, all), "No peer groups to compare yet.");
  assert.equal(inLineText(undefined), "No peer groups to compare yet.");
});
