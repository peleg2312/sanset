// FI state in plain words (web/src/fistate.ts): the FI card of a SAN path lane and the FI page answer.
import { test } from "node:test";
import assert from "node:assert/strict";
import { fiLane, fiVerdict, numTone } from "../src/fistate.ts";

const lane = { UCSDomain: "ucs-03", FISide: "A", Switch: "mds-a-01", SwitchPort: "port-channel10", FIPortChannel: "10", FIUplinks: ["1/25", "1/26", "1/27", "1/28"], FIPinnedBy: "ucs" as const };
const nums = { RxBps: null, TxBps: null, Util: null, Errors: null, MDSUtil: null, MDSCRC: null, MDSTxWait: null, MDSCredit: null };

test("FI lane state", () => {
  const cases: { name: string; p: Partial<typeof lane> & { FIUplinksDown?: string[] }; h?: object; state: string; sub: string; title?: RegExp }[] = [
    { name: "all up", p: {}, state: "ok", sub: "PC 10, 4 uplinks", title: /pinned by UCS/ },
    { name: "some down", p: { FIUplinksDown: ["1/26"] }, state: "warn", sub: "PC 10: 3 of 4 up", title: /down: 1\/26/ },
    { name: "all down", p: { FIUplinksDown: ["1/25", "1/26", "1/27", "1/28"] }, state: "crit", sub: "PC 10 down" },
    { name: "one uplink down", p: { FIPortChannel: undefined, FIUplinks: ["1/25"], FIUplinksDown: ["1/25"] }, state: "crit", sub: "uplink 1/25 down" },
    { name: "busy", p: {}, h: { Util: 0.75 }, state: "warn", sub: "uplinks 75% busy" },
    { name: "very busy", p: {}, h: { Util: 0.95 }, state: "crit", sub: "uplinks 95% busy" },
    { name: "errors", p: {}, h: { Errors: 12 }, state: "warn", sub: "12 errors/h" },
    { name: "major fault on lane", p: {}, h: { Faults: [{ Port: "1/27", Code: "F0276", Severity: "major", Descr: "link down" }] }, state: "warn", sub: "UCS fault F0276" },
    { name: "minor fault ignored", p: {}, h: { Faults: [{ Port: "1/27", Code: "F1", Severity: "minor", Descr: "x" }] }, state: "ok", sub: "PC 10, 4 uplinks" },
    { name: "fault on other port ignored", p: {}, h: { Faults: [{ Port: "1/31", Code: "F2", Severity: "critical", Descr: "x" }] }, state: "ok", sub: "PC 10, 4 uplinks" },
    { name: "logins", p: { FIPinnedBy: "logins" }, state: "ok", sub: "PC 10, 4 uplinks", title: /matched by fabric login/ },
  ];
  for (const c of cases) {
    const h = c.h ? { Domain: "ucs-03", Side: "A", Uplinks: null, Down: null, Faults: null, Util: null, Errors: null, ...c.h } : undefined;
    const got = fiLane({ ...lane, ...c.p } as Parameters<typeof fiLane>[0], h as Parameters<typeof fiLane>[1]);
    assert.equal(got.state, c.state, c.name);
    assert.equal(got.sub, c.sub, c.name);
    assert.ok(got.sub.length <= 19, `${c.name}: "${got.sub}" fits the card`);
    if (c.title) assert.match(got.title, c.title, c.name);
  }
});

test("numTone limits", () => {
  assert.equal(numTone(undefined).tone, "ok");
  assert.equal(numTone({ ...nums, MDSUtil: 0.95 }).tone, "crit");
  assert.equal(numTone({ ...nums, MDSTxWait: 2 }).tone, "warn");
  assert.equal(numTone({ ...nums, MDSTxWait: 12 }).tone, "crit");
  assert.equal(numTone({ ...nums, MDSCRC: 3 }).why[0], "3 CRC errors/h at the MDS");
  assert.equal(numTone({ ...nums, MDSCredit: 1 }).tone, "warn");
});

test("FI page verdict", () => {
  const up = (Port: string, State = "up") => ({ Port, PortChannel: "10", State, Speed: 32, MaxSpeed: 32, Xcvr: "", WWPN: "", Switch: "mds-a-01", SwitchPort: "port-channel10", Fabric: "A", Pinned: -1 });
  const base = { Domain: "ucs-03", Side: "A", Site: "", Peer: "B", PinningKnown: true, VHBAs: null, Faults: null, StatsAvailable: false, Notes: null };
  const pc = (MembersUp: number) => [{ ID: "10", Name: "", State: MembersUp ? "up" : "down", Speed: 128, Members: 4, MembersUp, Switch: "mds-a-01", SwitchPort: "port-channel10", Pinned: 40 }];
  const ok = fiVerdict({ ...base, Uplinks: ["1/25", "1/26", "1/27", "1/28"].map((p) => up(p)), PortChannels: pc(4), Numbers: { "pc-10": { ...nums, MDSUtil: 0.32 } } });
  assert.equal(ok.tone, "ok");
  assert.equal(ok.headline, "All 4 uplinks up, port-channel 10 at 32% of 128 Gbps.");
  const part = fiVerdict({ ...base, Uplinks: [up("1/25"), up("1/26", "link-down"), up("1/27"), up("1/28")], PortChannels: pc(3), Numbers: null });
  assert.equal(part.tone, "warn");
  assert.match(part.headline, /port-channel 10 runs on 3 of 4 links/);
  const dead = fiVerdict({ ...base, Uplinks: ["1/25", "1/26"].map((p) => up(p, "down")), PortChannels: pc(0), Numbers: null });
  assert.equal(dead.tone, "crit");
  const none = fiVerdict({ ...base, Uplinks: null, PortChannels: null, Numbers: null });
  assert.equal(none.tone, "none");
  const fault = fiVerdict({ ...base, Uplinks: [up("1/25")], PortChannels: null, Numbers: {}, Faults: [{ Port: "1/25", Code: "F0276", Severity: "major", Descr: "port failed" }] });
  assert.equal(fault.tone, "warn");
  assert.match(fault.headline, /port failed/);
  // The MDS end reports no TxWait (NX-OS 8.2): slow drain not measured, never "the MDS never waited".
  const drain = (n: object) => fiVerdict({ ...base, Uplinks: [up("1/25")], PortChannels: pc(1), Numbers: { "pc-10": { ...nums, MDSUtil: 0.3, ...n } } }).checks.find((c) => c.k === "drain")!;
  assert.equal(drain({}).tone, "none");
  assert.match(drain({}).text, /not measured/);
  assert.equal(drain({ MDSTxWait: 0 }).text, "the MDS never waited on this FI");
});

test("FI lane problem sentence", () => {
  const got = fiLane({ ...lane, FIUplinksDown: ["1/26"] });
  assert.equal(got.text, "port-channel 10 runs on 3 of 4 uplinks (1/26 down): less bandwidth, no outage.");
  assert.equal(fiLane(lane).text, "");
});

test("FI lane: load and errors from the MDS end when UCS has no counters", () => {
  const h = (x: object) => ({ Domain: "ucs-03", Side: "A", Uplinks: null, Down: null, Faults: null, Util: null, Errors: null, ...x }) as Parameters<typeof fiLane>[1];
  const busy = fiLane(lane as Parameters<typeof fiLane>[0], h({ MDSUtil: 0.92 }));
  assert.equal(busy.state, "crit");
  assert.equal(busy.sub, "uplinks 92% busy");
  assert.match(busy.text, /MDS end/);
  const crc = fiLane(lane as Parameters<typeof fiLane>[0], h({ MDSUtil: 0.1, MDSErrors: 4 }));
  assert.equal(crc.state, "warn");
  assert.match(crc.text, /4 CRC errors .* land on the MDS/);
  // UCS counters win when both are there.
  assert.equal(fiLane(lane as Parameters<typeof fiLane>[0], h({ Util: 0.2, MDSUtil: 0.95 })).state, "ok");
});
