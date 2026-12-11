// Three analyses that need no model (internal/analysis): the odd one out among peers,
// what the slow VMs share, and who is hurting one slow object. Numbers and verdicts come from the API.
import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayHref, notReached, fmtTime, num, qs, ratio } from "../api";
import { inLineText } from "../outliers";
import { usePresent } from "./present";
import { Sev } from "./Sev";
import { LoadingRows } from "./Status";
import { HOURS_WINDOWS, hoursWords, panelWindow, windowText } from "../panelwin";
import "./analysis.css";

export type PeerOutlier = {
  Kind: string; What: string; Group: string; Member: string; Value: number; PeerMedian: number; Unit: string;
  Peers: number; Ratio: number; Z?: number; N?: number; Also?: number; Link?: string; Next: string;
};
export type Outliers = { Outliers: PeerOutlier[]; Checked: Record<string, number>; Errors?: string[]; NotCovered: string[]; At: string };
export type SharedAttr = {
  Kind: string; Value: string; Slow: number; All: number; SlowPct: number; AllPct: number; Lift: number; SlowOfIt: number; Same?: string[];
  Label: string; Name: string; Text: string; Link?: string;
};
export type Shared = { SlowVMs: number; AllVMs: number; Unknown: number; Shared: SharedAttr[]; Verdict: string; TookMs: number };
export type ContSuspect = { Name: string; Kind: string; Shared: string; Link?: string; Corr: number; Rise: number; Before: number; After: number; ChangedAt?: string; First: boolean; LeadMin: number; TopVM?: string; TopVMLink?: string; TopVMIOPS?: number };
export type Contention = {
  Kind: string; Object: string; Window: string; Verdict: "self" | "contention" | "unclear" | "steady" | "nodata"; Title: string; Detail: string;
  ChangedAt?: string; Suspects: ContSuspect[]; Candidates: number; Errors?: string[]; NotCovered: string[];
};

const kindName: Record<string, string> = {
  "host-storage": "Host vs other hosts on its storage", "fe-port": "Front-end port vs the array's others",
  sds: "SDS vs its pool's others", "hba-crc": "HBA errors vs the host's other HBAs", "hba-util": "HBA traffic vs the host's other HBAs",
  "pc-member": "Port-channel member traffic vs its other members",
};

/** The sentence of one outlier: only the names are links (the odd host or port, and a PowerMax array), not the
 * whole sentence. */
function OutlierWhat({ o }: { o: PeerOutlier }) {
  const name = o.Member.split("/").pop() ?? "";
  const at = name && o.Link ? o.What.indexOf(name) : -1;
  const head = at < 0 ? "" : o.What.slice(0, at);
  const rest = at < 0 ? o.What : o.What.slice(at + name.length);
  // "PowerMax 000120000010" in the rest of the sentence opens that array.
  const parts = rest.split(/(PowerMax \d{9,})/);
  return (
    <>
      {head}
      {at >= 0 && <Link to={o.Link!}><b>{name}</b></Link>}
      {parts.map((x, i) => (i % 2 ? <Link key={i} to={arrayHref(x.slice(9))}>{x}</Link> : x))}
      {at < 0 && o.Link && <> <Link to={o.Link}>open</Link></>}
    </>
  );
}

/** The odd one out among peers (GET /api/outliers), for Home. */
export function PeerOutliers({ top = 6 }: { top?: number }) {
  const q = useQuery({ queryKey: ["outliers"], queryFn: ({ signal }) => api<Outliers>("/api/outliers", signal), retry: false, refetchInterval: 60_000 });
  const present = usePresent();
  const [all, setAll] = useState(false);
  const rows = q.data?.Outliers ?? [];
  const shown = all ? rows : rows.slice(0, top);
  return (
    <section className="pn" aria-labelledby="h-peer">
      <div className="ph"><h2 id="h-peer">Odd one out<span className="count">{q.data ? num(rows.length) : ""}</span></h2><span className="note">Against peers that should behave alike: median and spread, itself left out</span></div>
      {!q.data ? (q.isPending ? <LoadingRows what="peer outliers" rows={3} /> : <div className="empty">{notReached(q.error)}</div>) : rows.length === 0 ? (
        <div className="empty">{inLineText(q.data.Checked, present)}</div>
      ) : (
        <>
          <ul className="an-rows">
            {shown.map((o) => (
              <li key={o.Kind + o.Group + o.Member} title={o.Next}>
                <Sev s={o.Kind === "host-storage" || o.Kind === "hba-crc" ? "crit" : "warn"} compact />
                <span><OutlierWhat o={o} />{o.Also ? <span className="note"> · and {num(o.Also)} more group{o.Also > 1 ? "s" : ""}</span> : null}</span>
                <span className="an-r"><b>{o.Ratio ? ratio(o.Ratio) : "only one"}</b></span>
              </li>
            ))}
          </ul>
          {/* What to do, once per kind of comparison (every row of a kind gives the same advice). */}
          <div className="an-foot an-next">
            {[...new Map(shown.map((o) => [`${o.Kind}|${o.Next}`, o])).values()].map((o) => <p key={o.Kind + o.Next} className="note"><b>{kindName[o.Kind] ?? o.Kind}:</b> {o.Next}</p>)}
            {rows.length > top && <button type="button" className="btn sm" onClick={() => setAll(!all)}>{all ? "Fewer" : `All ${num(rows.length)}`}</button>}
          </div>
        </>
      )}
    </section>
  );
}

/** What the slow VMs share (GET /api/estate/slow/shared), on the slow VM list. */
export function SlowShared() {
  const q = useQuery({ queryKey: ["slow-shared"], queryFn: ({ signal }) => api<Shared>("/api/estate/slow/shared", signal), retry: false, refetchInterval: 60_000 });
  const d = q.data;
  if (!d) return q.isPending ? <section className="pn" aria-label="What the slow VMs share"><LoadingRows what="what the slow VMs share" rows={2} /></section> : null;
  if (d.SlowVMs < 3) return null;
  return (
    <section className="pn" aria-labelledby="h-shared">
      <div className="ph"><h2 id="h-shared">What the slow VMs share</h2><span className="note">{num(d.SlowVMs)} slow VMs against all {num(d.AllVMs)}, over every part of their path</span></div>
      <p className="an-verdict">{d.Verdict}</p>
      {d.Shared.length > 0 && (
        <ul className="an-rows">
          {d.Shared.slice(0, 6).map((a) => (
            <li key={a.Kind + a.Value}>
              <span className="an-bars" aria-hidden="true"><i style={{ width: `${a.SlowPct}%` }} /><i className="all" style={{ width: `${Math.max(1, a.AllPct)}%` }} /></span>
              <span>{a.Link ? <Link to={a.Link}>{a.Text}</Link> : a.Text}{a.Same?.length ? <span className="note"> · same VMs: {a.Same.join(", ")}</span> : null}</span>
              <span className="an-r" title="Share of slow VMs over share of all VMs"><b>{ratio(a.Lift)}</b></span>
            </li>
          ))}
        </ul>
      )}
      <div className="an-foot note">Red: share of slow VMs. Grey: share of all VMs. Shared is where to look, not proof of the cause.</div>
    </section>
  );
}

export type ContQuery = { kind: "vm" | "sg" | "pf-volume" | "na-lun"; vc?: string; name?: string; array?: string; sg?: string; system?: string; volume?: string; cluster?: string; svm?: string; lun?: string; window?: string };

/** Who is hurting one slow object (GET /api/contention): self-inflicted or the neighbours that rose first. */
/**
 * cause: the diagnosis case already shown on the page. When it names something other than the object's own load
 * (a QoS limit, a busy front end) and this check says "self-inflicted", the two would read as a contradiction to a
 * non-expert: the load rise is then shown as one supporting fact, not as a second verdict.
 */
export function WhoIsHurting({ q: base, cause, range }: { q: ContQuery; cause?: string; range?: string }) {
  // range: the page's chart range; the check follows it up to 12 hours (its windows) and says which it read.
  const p: ContQuery = range ? { ...base, window: panelWindow(range, HOURS_WINDOWS).win } : base;
  const q = useQuery({ queryKey: ["contention", p], queryFn: ({ signal }) => api<Contention>(`/api/contention${qs(p)}`, signal), retry: false, refetchInterval: 120_000 });
  const d = q.data;
  if (!d) return q.isPending ? <section className="pn" aria-label="Who is hurting it"><LoadingRows what="who is hurting it" rows={2} /></section> : null;
  if (d.Verdict === "nodata") return null;
  const tone = d.Verdict === "contention" ? "crit" : d.Verdict === "steady" ? "ok" : "warn";
  const wt = range ? windowText(range, HOURS_WINDOWS) : `last ${hoursWords(d.Window)}`;
  const other = !!cause && d.Verdict === "self" && !/(?:-load|host-queue|host-guest)$/.test(cause);
  // The cause above is a limit or an array event (QoS, host I/O limit, rebuild) and no neighbour rose:
  // "neither its load nor a neighbour explains it" would read as a second, contradicting verdict.
  const explained = !!cause && d.Verdict !== "contention" && d.Verdict !== "self" && /(?:throttle|limit|rebuild)/.test(cause);
  if (explained) {
    return (
      <section className="pn" aria-labelledby="h-hurt">
        <div className="ph"><h2 id="h-hurt">Who is hurting it</h2><span className="note">{wt}</span></div>
        <div className="callout slim ok" style={{ margin: "12px 16px" }}><p><b>No neighbour.</b> Its own load and the {num(d.Candidates)} objects that share its front end, pool or host stayed flat: the cause above explains the slowdown on its own.</p></div>
      </section>
    );
  }
  if (other) {
    return (
      <section className="pn" aria-labelledby="h-hurt">
        <div className="ph"><h2 id="h-hurt">Its own load</h2><span className="note">{wt}</span></div>
        <p className="pb" style={{ margin: 0 }}>It is also doing more work than before, which makes the cause above hurt more. {d.Detail}</p>
      </section>
    );
  }
  return (
    <section className="pn" aria-labelledby="h-hurt">
      <div className="ph"><h2 id="h-hurt">Who is hurting it</h2><span className="note">{wt}: its own load against {num(d.Candidates)} neighbours on the same front end, pool or host</span></div>
      <div className={`callout slim ${tone === "ok" ? "ok" : "crit"}`} style={{ margin: "12px 16px" }}><p><b>{d.Title}.</b> {d.Detail}</p></div>
      {d.Suspects.length > 0 && (
        <ul className="an-rows">
          {d.Suspects.map((s) => (
            <li key={s.Kind + s.Name}>
              <Sev s={s.First ? "crit" : "warn"} compact />
              <span>{s.Link ? <Link to={s.Link}><b>{s.Name}</b></Link> : <b>{s.Name}</b>} <span className="note">shares {s.Shared}</span><br />
                <span className="note">IOPS {num(Math.round(s.Before))} → {num(Math.round(s.After))}{s.ChangedAt ? `, from ${fmtTime(s.ChangedAt)}` : ""}{s.LeadMin > 0 ? `, ${Math.round(s.LeadMin)} min before it slowed` : s.LeadMin < 0 ? `, ${Math.round(-s.LeadMin)} min after` : s.ChangedAt ? ", as it slowed" : ""}</span>
                {s.TopVM && <><br /><span className="note">Busiest VM on it: {s.TopVMLink ? <Link to={s.TopVMLink}><b>{s.TopVM}</b></Link> : <b>{s.TopVM}</b>} ({num(Math.round(s.TopVMIOPS ?? 0))} IOPS now)</span></>}</span>
              <span className="an-r" title="Correlation of its IOPS with the victim's latency"><b>{ratio(s.Rise)}</b> <span className="note">r {s.Corr.toFixed(2)}</span></span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
