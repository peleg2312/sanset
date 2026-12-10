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
  assert.equal(isISL({ Port: "san-port-channel4", Mode: "" }), true, "no mode, no logins: as before");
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
  assert.equal(pcIsISL({ Name: "port-channel7", Members: null }, ports), true, "nothing known");
});
