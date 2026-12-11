// NOC wall screen (/wall): URL parameters, the panel cycle and how each tile reads.
import { test } from "node:test";
import assert from "node:assert/strict";
import { countTone, panelAt, runwayText, runwayTone, soonestPools, wallParams, wallPanels } from "../src/wall.ts";

test("wall URL parameters", () => {
  assert.deepEqual(wallParams(""), { cycle: 30, panels: [...wallPanels], theme: "dark" });
  assert.deepEqual(wallParams("?cycle=45&panels=slow,capacity"), { cycle: 45, panels: ["slow", "capacity"], theme: "dark" });
  assert.equal(wallParams("?cycle=2").cycle, 10, "at least 10 s: a TV that flips every 2 s cannot be read");
  assert.equal(wallParams("?cycle=99999").cycle, 600);
  assert.equal(wallParams("?cycle=0").cycle, 0, "0 holds one panel");
  assert.equal(wallParams("?cycle=abc").cycle, 30);
  assert.deepEqual(wallParams("?panels=Fabric,nope,fabric").panels, ["fabric"], "unknown and repeated panels are left out");
  assert.deepEqual(wallParams("?panels=nope").panels, [...wallPanels], "nothing known: every panel");
  assert.equal(wallParams("?theme=light").theme, "light");
  assert.equal(wallParams("?theme=blue").theme, "dark");
});

test("panel cycle", () => {
  const p = ["problems", "slow", "sources"] as const;
  assert.equal(panelAt(p, 30, 0), 0);
  assert.equal(panelAt(p, 30, 29.9), 0);
  assert.equal(panelAt(p, 30, 30), 1);
  assert.equal(panelAt(p, 30, 95), 0, "round the list");
  assert.equal(panelAt(p, 0, 500), 0, "cycle 0 holds");
  assert.equal(panelAt(["slow"], 30, 500), 0);
  assert.equal(panelAt(p, 30, -5), 0);
});

test("tile tones and runway text", () => {
  assert.equal(countTone(undefined), "none", "unknown is never green");
  assert.equal(countTone(0), "ok");
  assert.equal(countTone(3), "crit");
  assert.equal(countTone(3, "warn"), "warn");
  assert.equal(runwayTone(null), "none");
  assert.equal(runwayTone(12), "crit");
  assert.equal(runwayTone(60), "warn");
  assert.equal(runwayTone(200), "ok");
  assert.equal(runwayText(null), "–");
  assert.equal(runwayText(0.4), "today");
  assert.equal(runwayText(29.9), "29 d");
  assert.equal(runwayText(150), "5 mo");
  assert.equal(runwayText(800), "2.2 y");
  assert.equal(runwayText(4000), "over 5 y");
});

test("pools that run out first", () => {
  const pool = (Name: string, Used: number, DaysLeft: number | null) => ({ Platform: "powermax", Array: "a", Name, Used, Total: 100, DaysLeft });
  const got = soonestPools([pool("slow", 50, 400), pool("flat", 40, null), pool("soon", 70, 20), pool("full", 97, null), pool("mid", 60, 90)], 3);
  assert.deepEqual(got.map((p) => p.Name), ["full", "soon", "mid"], "full first, then fewest days; no trend left out");
  assert.deepEqual(soonestPools(null, 3), []);
});
