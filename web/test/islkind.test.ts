// ISL vs FI port-channels (web/src/islkind.ts): the site's "ISL 19" with no ISL at all.
import { test } from "node:test";
import assert from "node:assert/strict";
import { isISL, pcIsISL } from "../src/islkind.ts";

test("port kinds", () => {
  assert.equal(isISL({ Port: "fc1/1", Mode: "E" }), true);
  assert.equal(isISL({ Port: "port-channel10", Mode: "TE" }), true);
  assert.equal(isISL({ Port: "port-channel1", Mode: "F", Logins: [{}] }), false, "F port-channel to a UCS FI");
  assert.equal(isISL({ Port: "port-channel2", Mode: "TF", Logins: [] }), false, "TF port-channel with no login yet");
  assert.equal(isISL({ Port: "port-channel3", Mode: "", Logins: [{}, {}] }), false, "logins behind it: an FI");
  assert.equal(isISL({ Port: "san-port-channel4", Mode: "" }), false, "no mode, no logins: not shown as an ISL (no E/TE evidence)");
  assert.equal(isISL({ Port: "fc1/5", Mode: "F", Logins: [{}] }), false);
});

test("port-channel rows", () => {
  const ports = [
    { Port: "port-channel1", Mode: "F", Logins: [{}] },
    { Port: "fc1/1", Mode: "F", Logins: [] }, { Port: "fc1/2", Mode: "F", Logins: [] },
    { Port: "fc2/1", Mode: "E", Logins: [] },
  ];
  assert.equal(pcIsISL({ Name: "port-channel1", Members: [{ Port: "fc1/1" }] }, ports), false);
  assert.equal(pcIsISL({ Name: "port-channel9", Members: [{ Port: "fc1/1" }, { Port: "fc1/2" }] }, ports), false, "F members: to an FI");
  assert.equal(pcIsISL({ Name: "port-channel8", Members: [{ Port: "fc2/1" }] }, ports), true);
  assert.equal(pcIsISL({ Name: "port-channel7", Members: null }, ports), false, "nothing known: not an ISL");
});

test("portKind: same rules as topology.PortKind", async () => {
  const { portKind, islTester, islLinkTester, isPortChannel } = await import("../src/islkind.ts");
  const cases: [Parameters<typeof portKind>[0], string, string[]?][] = [
    [{ Port: "fc1/1", Mode: "TE", State: "trunking" }, "isl"],
    [{ Port: "fc1/2", Mode: "E", State: "isolated" }, "isl"],
    [{ Port: "fc1/3", Mode: "E", State: "down" }, "unused"],
    [{ Port: "fc1/4", Mode: "", State: "sfpAbsent" }, "unused"],
    [{ Port: "port-channel1", Mode: "F", State: "up", Logins: [{ Host: "esx1" }, { Host: "esx2" }] }, "fi"],
    [{ Port: "port-channel2", Mode: "", State: "up" }, "other", ["F", "F"]],
    [{ Port: "port-channel3", Mode: "", State: "up" }, "isl", ["TE", "--"]],
    [{ Port: "san-port-channel 4", Mode: "--", State: "up" }, "other"],
    [{ Port: "fc1/5", Mode: "F", State: "up", Logins: [{ FI: "dom1/A" }] }, "fi"],
    [{ Port: "fc1/6", Mode: "NP", State: "up", Logins: [{ Host: "esx3" }] }, "core"],
    [{ Port: "fc1/7", Mode: "TNP", State: "trunking" }, "core"],
    [{ Port: "fc2/1", Mode: "F", State: "up", Logins: [{ WWPN: "20:01:00:a0:98:00:00:01" }, { WWPN: "20:02:00:a0:98:00:00:01" }] }, "array"],
    [{ Port: "fc2/2", Mode: "F", State: "up", Logins: [{ WWPN: "50:00:09:73:00:00:00:01", Array: "000120000412" }] }, "array"],
    [{ Port: "fc2/3", Mode: "F", State: "up", Logins: [{ Host: "esx4" }] }, "host"],
    [{ Port: "fc2/4", Mode: "F", State: "up", Logins: [{ WWPN: "10:00:00:00:c9:00:00:09" }] }, "other"],
  ];
  for (const [p, want, mm] of cases) assert.equal(portKind(p, mm), want, `${p.Port} ${p.Mode}`);
  assert.equal(isPortChannel("Port-Channel 10"), true);
  assert.equal(isPortChannel("po7"), true);
  assert.equal(isPortChannel("fc1/1"), false);

  // A switch shaped like the site: F port-channels to two FIs, one TE ISL port-channel with TE members, one lone E,
  // one down ISL port-channel, an NP uplink. ISL count 2 live; the ISLs tab also lists the down one.
  const ports = [
    { Port: "port-channel1", Mode: "F", State: "up", Logins: [{ Host: "a" }, { Host: "b" }] },
    { Port: "port-channel2", Mode: "", State: "up", Logins: [] },
    { Port: "fc3/1", Mode: "F", State: "up", Logins: [] },
    { Port: "port-channel10", Mode: "TE", State: "trunking", Logins: [] },
    { Port: "fc2/1", Mode: "TE", State: "trunking", Logins: [] },
    { Port: "fc4/1", Mode: "E", State: "up", Logins: [] },
    { Port: "port-channel11", Mode: "", State: "down", Logins: [] },
    { Port: "fc5/1", Mode: "NP", State: "up", Logins: [] },
  ];
  const pcs = [{ Name: "port-channel1", Members: null }, { Name: "port-channel2", Members: [{ Port: "fc3/1" }] },
    { Name: "port-channel10", Members: [{ Port: "fc2/1" }] }, { Name: "port-channel11", Members: [] }];
  const live = ports.filter(islTester(ports, pcs)).map((p) => p.Port);
  assert.deepEqual(live, ["port-channel10", "fc2/1", "fc4/1"], "F port-channels (with or without own mode) and NP are not ISLs");
  const link = ports.filter(islLinkTester(ports, pcs)).map((p) => p.Port);
  assert.deepEqual(link, ["port-channel10", "fc2/1", "fc4/1", "port-channel11"]);
});
