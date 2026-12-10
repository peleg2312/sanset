// Time machine: a VM, host or LUN as it was at a past time (docs/time-machine.md).
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
// Type imports only, so the helpers run under plain Node (web/test/timemachine.test.ts).
import type { Change, MaintWindow } from "./changes";
import type { IncidentRow } from "./health";
import type { Series } from "./perf";

export type TMKind = "vm" | "host" | "lun";
export type TMField = { Field: string; Then: string; Now: string; Changed: boolean; Unsure?: string };
export type TMSection = { Kind: TMKind; Key: string; Title: string; ThenExists: boolean; NowExists: boolean; Fields: TMField[] | null };
export type TMGap = { Since: string; Until: string; What: string };
export type TMSuspect = { Kind: string; Name: string; Shared: string; Link?: string; Before: number; After: number; ChangedAt?: string; First?: boolean };
export type TimeMachine = {
  Kind: TMKind; Key: string; At: string; BuiltAt: string; HistoryFrom: string; BeforeHistory: boolean; Kept: boolean;
  Sections: TMSection[] | null; Gaps: TMGap[] | null; ThenRefs: string[] | null; NotKept: string[] | null;
  ChangesBefore: Change[]; ChangesBeforeTotal: number; ChangesAfter: number;
  Incidents: IncidentRow[]; IncidentsElsewhere: number; Maintenance: MaintWindow[];
  Latency?: { Label?: string; Start?: string; End?: string; Series?: Record<string, Series[]> | null; Note?: string; Error?: string };
  Diagnosis?: { Verdict: string; Title: string; Detail: string; Window: string; Suspects: TMSuspect[] | null };
  DiagnosisNote?: string;
};

/** The API path of an object at a time. */
export function timeMachinePath(kind: TMKind, key: string, at: string): string {
  const k = kind === "lun" ? encodeURIComponent(key) : key.split("/").map(encodeURIComponent).join("/");
  return `/api/timemachine/${kind}/${k}?at=${encodeURIComponent(at)}`;
}

const fixedLabel: Record<string, string> = {
  exists: "Exists", host: "ESXi host", cluster: "Cluster", datastores: "Datastores", devices: "Datastore LUNs", rdms: "RDMs",
  missing: "LUNs its host did not see", fabrics: "Fabrics in use", hbas: "HBAs", "device count": "LUNs the host sees",
  array: "Array", size: "Size", "storage groups": "Storage groups", "mapped sdcs": "Mapped SDCs", hosts: "Hosts that see it", "host list": "Host list",
};
const hbaLabel: Record<string, string> = { login: "switch port", fi: "fabric interconnect", zones: "zones", targets: "zoned array ports" };

/** A field's label for people: "HBA 20:00:…:43:00 switch port" for per-HBA fields. */
export function fieldLabel(f: string): string {
  if (fixedLabel[f]) return fixedLabel[f];
  const i = f.indexOf(" ");
  const what = hbaLabel[f.slice(0, i)];
  return what ? `HBA ${f.slice(i + 1)} ${what}` : f;
}

/** The lines of the "then vs now" diff: every changed field of every object. */
export function diffRows(t: Pick<TimeMachine, "Sections">): { object: string; field: string; then: string; now: string; unsure?: string }[] {
  const out: { object: string; field: string; then: string; now: string; unsure?: string }[] = [];
  for (const s of t.Sections ?? []) {
    if (!s.ThenExists || !s.NowExists) {
      if (s.ThenExists !== s.NowExists) out.push({ object: s.Title, field: "Exists", then: s.ThenExists ? "yes" : "no", now: s.NowExists ? "yes" : "no" });
      continue;
    }
    for (const f of s.Fields ?? []) {
      if (f.Changed) out.push({ object: s.Title, field: fieldLabel(f.Field), then: f.Then || "none", now: f.Now || "none", unsure: f.Unsure });
    }
  }
  return out;
}

/** A datetime-local input's value ("2026-12-08T03:12") for a time, in the browser's zone. */
export function toLocalInput(d: Date): string {
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

/** A datetime-local input's value as RFC 3339 with the browser's offset ("2026-12-08T03:12:00+02:00"); "" when not a time. */
export function fromLocalInput(v: string): string {
  const m = /^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d)$/.exec(v);
  if (!m) return "";
  const d = new Date(+m[1], +m[2] - 1, +m[3], +m[4], +m[5]);
  if (isNaN(d.getTime())) return "";
  const off = -d.getTimezoneOffset();
  const p = (n: number) => String(Math.floor(Math.abs(n))).padStart(2, "0");
  return `${m[1]}-${m[2]}-${m[3]}T${m[4]}:${m[5]}:00${off >= 0 ? "+" : "-"}${p(off / 60)}:${p(off % 60)}`;
}
