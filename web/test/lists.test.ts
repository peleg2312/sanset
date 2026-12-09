import test from "node:test";
import assert from "node:assert/strict";
import { lists } from "../src/lists.ts";

type R = { Rows: number[]; Errors: string[] | null; Total: number; Extra?: string[] };

test("lists: null and missing lists become empty, the rest is untouched", () => {
  const cases: { name: string; in: R; keys: (keyof R)[]; want: R }[] = [
    { name: "null", in: { Rows: null as unknown as number[], Errors: null, Total: 0 }, keys: ["Rows", "Errors"], want: { Rows: [], Errors: [], Total: 0 } },
    { name: "missing", in: { Total: 3 } as unknown as R, keys: ["Rows", "Extra"], want: { Rows: [], Extra: [], Total: 3 } as R },
    { name: "kept", in: { Rows: [1, 2], Errors: ["x"], Total: 2 }, keys: ["Rows", "Errors"], want: { Rows: [1, 2], Errors: ["x"], Total: 2 } },
    { name: "other keys stay null", in: { Rows: [1], Errors: null, Total: 1 }, keys: ["Rows"], want: { Rows: [1], Errors: null, Total: 1 } },
  ];
  for (const c of cases) assert.deepEqual(lists(c.in, ...c.keys), c.want, c.name);
});

test("lists: does not change its input", () => {
  const d = { Rows: null as unknown as number[] };
  lists(d, "Rows");
  assert.equal(d.Rows, null);
});
