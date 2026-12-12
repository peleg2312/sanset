import { type ReactNode } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { ErrLine } from "./Status";
import { api, arrayHref, arrayLabel, changeKinds, changeRefLink, enc, fmtDateTime, fmtDayHeading, fmtTime, num, qs, refLink, type Change, type ChangePage } from "../api";

import "../pages/vm.css"; // .chg-det link and clamp rules
import { objectHref } from "../links";

const kindName = Object.fromEntries(changeKinds);

// Calm by default: red only where something was taken away for good (a LUN unpresented, a zone deleted).
// Problems that appear and ports that log out are already red where they matter (status pills, banners).
function tone(c: Change): "crit" | "info" {
  return /deleted|unpresented|removed|unmapped/.test(c.Action.toLowerCase()) ? "crit" : "info";
}

/** 24-hour local time, with the day unless withDay is false: "Dec 7 21:23" or "21:23". */
export function when(iso: string, withDay = true): string {
  return withDay ? fmtDateTime(iso) : fmtTime(iso);
}

/** When change history began inside the window (the first map build was less than `ms` ago): "nothing changed" then only covers
 * the time since, so say "since <time>" instead of a false "in the last 24 h". Returns that start time, or "". */
export function historyStart(from: string | undefined, ms: number): string {
  return from && Date.parse(from) > Date.now() - ms ? from : "";
}

/** The object a change is mostly about, as a link: the first VM, host, device or switch it touches. */
function mainLink(c: Change): string {
  // A config change opens the switch's config diff of that day.
  if (c.Kind === "config") return `/fabric/${encodeURIComponent(c.Object)}?tab=changes&cfg=${c.At.slice(0, 10)}`;
  for (const pre of ["vm:", "host:", "lun:", "switch:", "port:", "ocp:"]) {
    const r = (c.Refs ?? []).find((x) => x.startsWith(pre) && !c.Gone?.includes(x));
    if (r) return changeRefLink(r);
  }
  return "";
}

/** The app says LUN where Unisphere says device. */
const lunWords = (s: string) => s.replace(/(?<!raw )\bdevices\b/g, "LUNs").replace(/(?<!raw )\bdevice\b/g, "LUN").replace(/^Devices\b/, "LUNs").replace(/^Device\b/, "LUN");

/** A trailing list of names ("…: vm1, vm2, vm3, vm4, …") keeps its first three and a "+N"; the full list stays in the title. */
function capList(s: string): string {
  const m = /^(.*: )([^\s,:]+(?:, [^\s,:]+){3,})(?: and (\d+) more)?$/s.exec(s);
  if (!m) return s;
  const items = m[2].split(", ");
  return `${m[1]}${items.slice(0, 3).join(", ")} +${items.length - 3 + Number(m[3] ?? 0)}`;
}

/** Long NAAs as "…" + their last 10 characters, LUN for device, arrays by full name; the full text stays in the cell's title. */
const shortDetail = (s: string) => arrays(capList(lunWords(s.replace(/\b(naa\.)?[0-9a-f]{24,32}\b/gi, (m) => `…${m.slice(-10)}`))));

/** Array serials by full name ("PowerMax 000197900412"), as serialsShort does, but never the tail of a shortened NAA ("…0123456789"). */
const arrays = (s: string) => s.replace(/(?<![…\w])(?:PowerMax )?(\d{9,})\b/g, (_, a: string) => arrayLabel(a));

const esc = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

/** Where each name in a change's text opens, from its refs: hosts, VMs, LUNs (by short NAA or PowerMax device ID),
 * switches and ports, storage groups, datastores and arrays ("PowerMax 000197900412", NetApp clusters). */
function refTargets(c: Change): Map<string, string> {
  const m = new Map<string, string>();
  const put = (k: string, v: string) => { if (k && !m.has(k)) m.set(k, v); };
  for (const r of c.Refs ?? []) {
    const i = r.indexOf(":");
    const kind = r.slice(0, i);
    const key = r.slice(i + 1);
    const tail = key.split("/").slice(1).join("/");
    switch (kind) {
      case "vm": case "host": put(tail, refLink(kind, key)); break;
      case "lun": {
        // An unpresented or deleted LUN has no page any more: its name stays plain text.
        if (c.Gone?.includes(r)) break;
        const to = refLink("lun", key);
        put(`…${key.slice(-10)}`, to);
        // PowerMax NAAs end in the device ID ("…5346000001fa34" is device 1FA34), which details list.
        if (/^naa\.60000970/i.test(key)) put(key.slice(-5).toUpperCase(), to);
        break;
      }
      case "switch": put(key, `/fabric/${enc(key)}`); break;
      case "port": { const [sw, ...p] = key.split("/"); put(`${sw} ${p.join("/")}`, `/fabric/${enc(sw)}${qs({ port: p.join("/") })}`); put(sw, `/fabric/${enc(sw)}`); break; }
      // A removed group has no page any more: its (empty) LUN list then, never a "not found".
      case "sg": put(tail, /deleted|removed/i.test(c.Action) ? `/luns${qs({ group: key })}` : objectHref("sg", { array: key.split("/")[0], sg: tail }) || `/luns${qs({ group: key })}`); break;
      case "ds": put(tail, refLink("datastore", key)); break;
      case "ontap": case "pfsystem": put(key, arrayHref(key)); break;
    }
  }
  return m;
}

/** The change text with every name it knows as a link; null when it names none. */
function linked(text: string, c: Change): ReactNode[] | null {
  const m = refTargets(c);
  const keys = [...m.keys()].sort((a, b) => b.length - a.length).map(esc);
  const re = new RegExp(`PowerMax \\d{9,}${keys.length ? `|(?<![\\w.:-])(?:${keys.join("|")})(?![\\w-])` : ""}`, "g");
  const out: ReactNode[] = [];
  let last = 0;
  let hit = false;
  for (let x; (x = re.exec(text));) {
    const t = x[0];
    const to = t.startsWith("PowerMax ") ? arrayHref(t.slice(9)) : m.get(t);
    if (!to) continue;
    if (x.index > last) out.push(text.slice(last, x.index));
    out.push(<Link key={x.index} className="cl-ref" to={to}>{t}</Link>);
    last = x.index + t.length;
    hit = true;
  }
  if (!hit) return null;
  if (last < text.length) out.push(text.slice(last));
  return out;
}

/**
 * A problem's detail starts with its name ("Single fabric (vm1): ..." or "Single fabric: 9 appeared: ...").
 * With a What column the name goes there and the detail keeps the rest.
 * Compact (object pages, no What column): the object is the page itself and the rest of the sentence already
 * says the problem, so "HBA not logged in (esx1): HBA … is not logged in" reads "HBA … is not logged in",
 * and a list of every object it hit ("14 appeared: vm1, vm2, …") becomes its count.
 */
function split(c: Change, compact: boolean): { what: string; detail: string } {
  const what = kindName[c.Kind] ?? c.Kind;
  if (c.Kind !== "problem") return { what, detail: c.Detail };
  const m = /^([^:(]+?)(?: \(([^)]*)\))?: (.*)$/s.exec(c.Detail);
  if (!m) return { what, detail: c.Detail };
  if (compact) {
    const n = /^(\d+) (appeared|cleared): /.exec(m[3]);
    return { what, detail: n ? `${m[1]} (${n[1]})` : m[2] ? m[3].charAt(0).toUpperCase() + m[3].slice(1) : `${m[1]}: ${m[3]}` };
  }
  return { what: m[1], detail: m[2] ? `${m[2]}: ${m[3]}` : m[3] };
}

/** Changes newest first, grouped by day. compact drops the kind column (used on object pages). */
export function ChangeList({ rows, compact = false, dim = false }: { rows: Change[]; compact?: boolean; dim?: boolean }) {
  let lastDay = "";
  return (
    <table className="st-tbl fixed chg-tbl" style={{ opacity: dim ? 0.5 : 1, transition: "opacity .18s" }}>
      <colgroup>
        <col style={{ width: 84 }} />
        {!compact && <col style={{ width: 200 }} />}
        <col style={{ width: 128 }} />
        <col />
      </colgroup>
      <thead><tr><th className="chg-when">When</th>{!compact && <th>What</th>}<th>Change</th><th>Detail</th></tr></thead>
      <tbody>
        {rows.map((c) => {
          const day = new Date(c.At).toDateString();
          const head = day !== lastDay;
          lastDay = day;
          const link = mainLink(c);
          const { what, detail } = split(c, compact);
          const text = shortDetail(detail);
          // A config change opens its diff as a whole; other details link each name they mention.
          const parts = c.Kind === "config" ? null : linked(text, c);
          return [
            head ? (
              <tr key={`d${c.ID}`} className="chg-day"><td className="chg-when" colSpan={compact ? 3 : 4}>{fmtDayHeading(c.At)}</td></tr>
            ) : null,
            <tr key={c.ID} className={`chg-row t-${tone(c)}`}>
              <td className="chg-when" title={`Seen between ${when(c.Since)} and ${when(c.At)} (two topology builds)`}>{when(c.At, false)}</td>
              {!compact && <td title={what !== kindName[c.Kind] ? kindName[c.Kind] : undefined}>{what}</td>}
              <td><span className={`tag ${tone(c)}`}>{lunWords(c.Action)}</span></td>
              <td className="chg-det" title={c.Detail}>
                {parts ? <span className="chg-txt">{parts}</span> : link ? <Link to={link}><span className="chg-txt">{text}</span></Link> : <span className="chg-txt">{text}</span>}
              </td>
            </tr>,
          ];
        })}
      </tbody>
    </table>
  );
}

/** Changes on one object's storage path ("vm:vc/name", "host:vc/name", "lun:naa", "switch:name"). */
export function usePathChanges(related: string, since = "30d") {
  return useQuery({
    queryKey: ["changes", { related, since }, 0],
    queryFn: ({ signal }) => api<ChangePage>(`/api/changes${qs({ related, since, limit: 50 })}`, signal),
    retry: false,
    staleTime: 60_000,
  });
}

/** Panel for object pages: the newest changes on the path, with a link to the rest. */
export function PathChanges({ related, what }: { related: string; what: string }) {
  const q = usePathChanges(related);
  const rows = q.data?.Rows ?? [];
  const SHOW = 6;
  // Nothing changed: one header line says so, no empty panel body under it.
  const none = q.isSuccess && rows.length === 0;
  const since = q.data?.From && new Date(q.data.From) > new Date(Date.now() - 30 * 864e5) ? q.data.From : "";
  return (
    <section className="pn" aria-labelledby="h-chg">
      <div className="ph" style={none ? { borderBottom: 0 } : undefined}>
        <h2 id="h-chg">What changed<span className="count">{q.data && !none ? num(q.data.Total) : ""}</span></h2>
        <span className="note">{none ? `nothing on ${what} ${since ? `since ${when(since)}` : "in 30 days"}` : `on ${what}, last 30 days`}</span>
      </div>
      {q.isPending ? (
        <div className="pb vmp-sk" role="status" aria-label="Loading changes">
          {[72, 58, 64].map((w) => <div key={w} className="skel" style={{ height: 18, width: `${w}%` }} />)}
        </div>
      ) : q.isError ? <ErrLine onRetry={() => void q.refetch()}>Change history not available.</ErrLine> : none ? null : (
        <>
          <div className="scroll"><ChangeList rows={rows.slice(0, SHOW)} compact /></div>
          {q.data.Total > SHOW && <div className="chg-foot"><Link className="more" to={`/history${qs({ related, since: "30d" })}`}>All {num(q.data.Total)} changes</Link></div>}
        </>
      )}
    </section>
  );
}
