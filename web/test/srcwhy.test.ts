// Sources page: the collector's last error and what to fix, and paused sources said apart.
import { test } from "node:test";
import assert from "node:assert/strict";
import { pausedNote, sourceErrorLines } from "../src/srcwhy.ts";

const hhmm = (t: number) => `t${t}`;

test("a failing source says its last error and what to fix", () => {
  const r = sourceErrorLines({ Status: "failing", LastError: "dial tcp 10.0.0.5:8443: connect: connection refused", LastErrorAt: 600, FailingSince: 0,
    Hint: "Nothing answers on that address and port: check the URL and port in Settings and that Unisphere is running." }, hhmm);
  assert.equal(r.error, "Last error t600, failing since t0: dial tcp 10.0.0.5:8443: connect: connection refused");
  assert.match(r.fix, /check the URL and port/);
});

test("a partial cycle says which part failed; a healthy source with no error says nothing", () => {
  const r = sourceErrorLines({ Status: "late", Partial: true, LastError: "array 000120000003: HTTP 503", LastErrorAt: 10 }, hhmm);
  assert.equal(r.error, "Part failed t10: array 000120000003: HTTP 503");
  assert.deepEqual(sourceErrorLines({ Status: "healthy" }, hhmm), { fix: "", error: "" });
  assert.deepEqual(sourceErrorLines({ Status: "failing" }, hhmm), { fix: "", error: "" });
});

test("paused sources are counted apart", () => {
  assert.equal(pausedNote([{ Paused: true }, {}, { Paused: true }]), ", 2 paused");
  assert.equal(pausedNote([{}]), "");
});
