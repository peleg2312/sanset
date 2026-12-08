// Plain words for non-experts: glossary words found in running text, and cause codes in everyday language.
import { test } from "node:test";
import assert from "node:assert/strict";
import { glossary, splitTerms } from "../src/glossary.ts";
import { plainCause, plainSpeed } from "../src/plain.ts";

test("splitTerms marks each glossary word once, longest match first", () => {
  const p = splitTerms("Storage group SG_1 is slow; the storage group and its HBA, HBA again");
  const marked = p.filter((x) => typeof x !== "string") as { text: string; k: string }[];
  assert.deepEqual(marked.map((m) => [m.text, m.k]), [["Storage group", "sg"], ["HBA", "hba"]]);
  assert.equal(p.map((x) => (typeof x === "string" ? x : x.text)).join(""), "Storage group SG_1 is slow; the storage group and its HBA, HBA again");
});

test("every auto word points at a glossary entry", () => {
  const text = "TxWait slow drain CRC fabric HBA SRP director ISL zone masking port group RDM LUN datastore ESXi IOPS SDC SDS aggregate QoS SRDF write pending rebuild MRU PVC snapshot CPU ready outstanding I/O ECT DAL VM minus array utilisation front end";
  for (const x of splitTerms(text)) if (typeof x !== "string") assert.ok(glossary[x.k], `no glossary entry ${x.k}`);
});

test("plainCause has a team and words for every documented code, and falls back by prefix", () => {
  for (const c of ["pmax-io-limit", "pf-rebuild", "na-throttle", "fab-crc", "host-guest", "path-dead-events"]) {
    const p = plainCause(c);
    assert.ok(p.what && p.todo && p.team, c);
  }
  assert.equal(plainCause("na-ems-disk").team, "storage");
  for (const c of ["fi-uplink-down", "fi-uplink-busy", "fi-port-errors", "fi-fault"]) assert.equal(plainCause(c).team, "san", c);
  assert.equal(plainCause("fab-new-thing").team, "san");
  assert.equal(plainCause("", "vm").team, "vmware");
});

test("plainSpeed says how far from usual", () => {
  assert.equal(plainSpeed(23, 1.1), "23 ms, about 21 times its usual 1.1 ms");
  assert.equal(plainSpeed(0.7, 1.1), "0.7 ms, as usual (1.1 ms)");
  assert.equal(plainSpeed(4.2, null), "4.2 ms");
  assert.equal(plainSpeed(null, 1), "");
});
