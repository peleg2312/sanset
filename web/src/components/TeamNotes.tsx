import { useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, qs } from "../api";
import { ErrLine } from "./Status";

// Team notes: the storage team's own text (runbooks, past incidents, notes) from the
// synced brain, shown as written. Nothing here is model output.

export type BrainHit = { path: string; kind: string; name?: string; title: string; snippet: string };
export type Related = { Hits: BrainHit[] | null; Project?: string; Commit?: string };

/** What a file is, from where the team keeps it. */
export function hitTag(h: BrainHit): string {
  const p = `/${h.path}`;
  if (p.includes("/runbooks/")) return "runbook";
  if (p.includes("/incidents/")) return "incident";
  if (p.includes("/captures/")) return "learned";
  if (h.kind === "knowledge") return "note";
  if (h.kind === "rules") return "rule";
  if (h.kind === "skill") return "how-to";
  return h.kind || "note";
}

const tagTip: Record<string, string> = {
  runbook: "A runbook the team wrote", incident: "What happened in a past incident", learned: "Something the team learned",
  note: "A team note", rule: "A team rule", "how-to": "Steps the team follows for this",
};

// Product names as people write them, for titles made from file names ("powermax-performance").
const words: Record<string, string> = {
  powermax: "PowerMax", powerflex: "PowerFlex", netapp: "NetApp", ontap: "ONTAP", mds: "MDS", san: "SAN", lun: "LUN", luns: "LUNs",
  vm: "VM", vms: "VMs", esxi: "ESXi", hba: "HBA", srdf: "SRDF", fc: "FC", ocp: "OpenShift", ucs: "UCS", sg: "storage group",
};

/** A markdown heading line's text ("# Trace the SAN path" -> "Trace the SAN path"), or "". */
const heading = (s: string) => /^#{1,6}\s+(.+)$/.exec(s.trim())?.[1].trim() ?? "";

/** A title people read: the file's own heading when its title is only a file name, else the file name in words. */
export function hitTitle(h: BrainHit): string {
  const t = h.title || h.name || h.path.split("/").filter((x) => !/^(SKILL|README)\.md$/i.test(x)).pop() || h.path;
  if (!/^[a-z0-9]+(?:[-_][a-z0-9]+)*(?:\.md)?$/.test(t)) return t;
  const hd = heading(h.snippet);
  if (hd) return hd;
  const w = t.replace(/\.md$/, "").split(/[-_]/).map((x) => words[x] ?? x);
  w[0] = w[0].charAt(0).toUpperCase() + w[0].slice(1);
  return w.join(" ");
}

/** The snippet's one useful line: nothing when it only repeats a heading, list numbers and bullets dropped. */
export function hitLine(h: BrainHit): string {
  const s = h.snippet.trim();
  if (heading(s)) return "";
  return s.replace(/^([-*+]|\d+[.)])\s+/, "");
}

/** The words a query sends: trimmed, deduped, at most 300 characters. */
export function notesQuery(parts: (string | null | undefined)[], max = 300): string {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const p of parts) {
    for (const w of (p ?? "").split(/\s+/)) {
      const k = w.toLowerCase();
      if (!w || seen.has(k)) continue;
      seen.add(k);
      out.push(w);
    }
  }
  let q = "";
  for (const w of out) {
    if ((q ? q.length + 1 : 0) + w.length > max) break;
    q = q ? `${q} ${w}` : w;
  }
  return q;
}

/** Inline `code` and **bold**, as text nodes only. */
function inline(s: string): ReactNode[] {
  const out: ReactNode[] = [];
  const re = /(`[^`]+`|\*\*[^*]+\*\*)/g;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = re.exec(s))) {
    if (m.index > last) out.push(s.slice(last, m.index));
    const t = m[0];
    out.push(t.startsWith("`") ? <code key={m.index}>{t.slice(1, -1)}</code> : <b key={m.index}>{t.slice(2, -2)}</b>);
    last = m.index + t.length;
  }
  if (last < s.length) out.push(s.slice(last));
  return out;
}

/** Markdown read plainly: headings bold, list lines indented, code blocks kept as they are. No HTML is injected. */
function MdText({ text, title }: { text: string; title: string }) {
  const lines = text.replace(/^---\n[\s\S]*?\n---\n/, "").replace(/^\s+/, "").split("\n");
  // The first heading already shows as the note's title.
  const same = (a: string, b: string) => a.toLowerCase().replace(/\W+/g, " ").trim() === b.toLowerCase().replace(/\W+/g, " ").trim();
  if (lines.length && same(heading(lines[0]), title)) {
    lines.shift();
    while (lines.length && !lines[0].trim()) lines.shift();
  }
  const out: ReactNode[] = [];
  let code: string[] | null = null;
  lines.forEach((l, i) => {
    if (/^\s*```/.test(l)) {
      if (code) {
        out.push(<pre key={i} className="tn-code">{code.join("\n")}</pre>);
        code = null;
      } else code = [];
      return;
    }
    if (code) { code.push(l); return; }
    const h = /^(#{1,6})\s+(.*)$/.exec(l);
    if (h) { out.push(<div key={i} className="tn-h">{inline(h[2])}</div>); return; }
    const li = /^(\s*)([-*+]|\d+[.)])\s+(.*)$/.exec(l);
    if (li) {
      const depth = Math.min(4, Math.floor(li[1].length / 2));
      out.push(<div key={i} className="tn-li" style={{ paddingLeft: 14 + depth * 14 }}><span aria-hidden="true">{/\d/.test(li[2]) ? li[2] : "•"}</span> {inline(li[3])}</div>);
      return;
    }
    if (!l.trim()) { out.push(<div key={i} className="tn-gap" />); return; }
    out.push(<div key={i}>{inline(l)}</div>);
  });
  if (code) out.push(<pre key="end" className="tn-code">{(code as string[]).join("\n")}</pre>);
  return <div className="tn-text">{out}</div>;
}

function Hit({ h, where }: { h: BrainHit; where: string }) {
  const [open, setOpen] = useState(false);
  const f = useQuery({
    queryKey: ["brain-file", h.path], enabled: open, staleTime: 600_000, retry: false,
    queryFn: ({ signal }) => api<{ Path: string; Kind: string; Text: string }>(`/api/brain/file${qs({ path: h.path })}`, signal),
  });
  const tag = hitTag(h);
  const title = hitTitle(h);
  const line = hitLine(h);
  return (
    <li className="tn-hit">
      <button type="button" className="tn-sum" aria-expanded={open} onClick={() => setOpen(!open)} title={`${h.path}${where}`}>
        <span className={`tag ${tag === "incident" ? "warn" : "info"}`} title={tagTip[tag]}>{tag}</span>
        <b>{title}</b>
        <span className="tn-chev" aria-hidden="true">{open ? "▾" : "▸"}</span>
      </button>
      {line && !open && <p className="tn-snip">{inline(line)}</p>}
      {open && (f.isPending ? <span className="skel" style={{ height: 60, display: "block" }} aria-hidden="true" />
        : f.isError ? <ErrLine onRetry={() => void f.refetch()}>Could not read the file: {(f.error as Error).message}</ErrLine>
          : <MdText text={f.data.Text} title={title} />)}
    </li>
  );
}

/** The team's own notes, runbooks and incidents that match the words in q. Draws nothing when none match. */
export function TeamNotes({ q, title = "Team notes" }: { q: string; title?: string }) {
  const query = q.trim().slice(0, 500);
  const r = useQuery({
    queryKey: ["brain-related", query], enabled: query.length > 0, staleTime: 600_000, retry: false,
    queryFn: ({ signal }) => api<Related>(`/api/brain/related${qs({ q: query, limit: 5 })}`, signal),
  });
  const hits = r.data?.Hits ?? [];
  if (!r.isSuccess || hits.length === 0) return null;
  const d = r.data;
  const where = `${d.Project ? ` in ${d.Project}` : ""}${d.Commit ? ` @ ${d.Commit.slice(0, 8)}` : ""}`;
  return (
    <section className="pn tn" aria-label={title}>
      <div className="ph"><h2>{title}<span className="count">{hits.length}</span></h2><span className="note">the team's own text, as written</span></div>
      <ul className="tn-list">{hits.map((h) => <Hit key={h.path} h={h} where={where} />)}</ul>
      <p className="tn-foot note">
        <Link to="/settings?tab=brain" title={`Synced from the team's notes repository${where}`}>Where these notes come from</Link>
      </p>
    </section>
  );
}
