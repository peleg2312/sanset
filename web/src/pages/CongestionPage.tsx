import type { ReactNode } from "react";
import { ErrText } from "../components/ErrText";
import "./fabric.css";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, congestionCauseText, enc, num, refLink, type CongestedPort, type CongestionResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { LogEvents } from "../components/LogEvents";
import { Purpose } from "../components/Purpose";
import { ListFilters, useListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { Select } from "../components/Select";
import { SortTh, sortRows } from "../components/SortTh";
import { facetOpts, matchText, type RowFilters } from "../components/listFilter";
import { setFilters } from "../components/urlState";
import { ArrayLink, ArrayPortLink } from "../components/ArrayLink";
import { CongestionProtection } from "./CongestionProtection";

const congSort: Record<string, (p: CongestedPort) => string | number> = {
  port: (p) => `${p.Switch} ${p.Port}`, to: (p) => p.Attached, cause: (p) => causeText[p.Cause] ?? p.Cause, tx: (p) => p.TxWaitPct, rx: (p) => p.RxWaitPct,
  busy: (p) => p.Util, loss: (p) => p.CreditLoss, peak: (p) => p.TxWaitPeak,
};
const kindText: Record<string, string> = { host: "Hosts", array: "Arrays", isl: "ISLs", fi: "FIs", core: "Core uplinks (NPV)", unused: "Down / unused", other: "Other" };

export const congestionRoles: { role: CongestedPort["Role"]; title: string; note: string }[] = [
  { role: "culprit", title: "Culprits", note: "the device on the port causes it" },
  { role: "spreading", title: "Spreading between switches", note: "ISLs carrying it back to the senders" },
  { role: "victim", title: "Victims", note: "held back, not the cause" },
];

export const causeText = congestionCauseText;

// One line each for a junior admin, on hover of the cause tag.
const causeWhy: Record<string, string> = {
  "slow-drain": "Slow drain: the device on this port takes its frames too slowly, so they queue in the switch and delay everyone sharing those buffers",
  "over-utilization": "Busy link: the device asks for more data than its link can carry",
  victim: "Held back: this device is fine; congestion elsewhere filled the switch's buffers",
  "isl-tx": "The switch at the far end of this link is not taking frames: congestion spreading between switches",
  "isl-rx": "This switch holds credits back on the link because its buffers are full: look for a slow device on this switch",
  "timeout-drops": "Frames dropped: the switch threw frames away after they waited past the drop timeout; each is an I/O the host retries",
};

export function waitPct(v: number): string {
  return v >= 10 ? `${v.toFixed(0)}%` : v >= 0.1 ? `${v.toFixed(1)}%` : v > 0 ? "<0.1%" : "–";
}

/** The Waiting column on /fabric and /congestion: no reading (null, or a switch that reports no TxWait) "–", a real 0 "0%". */
export function txWaitText(v: number | null | undefined, measured = true): string {
  return v == null || !measured ? "–" : v === 0 ? "0%" : waitPct(v);
}

/** "Connected to" on the congestion and optics tables: a host or a PowerMax links to its page
 *  ("PowerMax 000197900745" links, its front-end port "FA-3D:4" follows in grey). */
export function AttachedCell({ p }: { p: { Kind: string; Host: string; Attached: string; Array?: string; ArrayPort?: string } }) {
  if (p.Kind === "host" && p.Host) {
    return <Link to={refLink("host", p.Host)}>{p.Attached}</Link>;
  }
  // The API names the array (PowerMax or NetApp) as its own field: link it to the array's front-end tab.
  if (p.Array) return <><ArrayLink name={p.Array} />{p.ArrayPort && <> <ArrayPortLink array={p.Array} port={p.ArrayPort} /></>}</>;
  const pm = p.Kind === "array" ? /^PowerMax (\d{9,})(?: (.+))?$/.exec(p.Attached) : null;
  if (pm) return <><ArrayLink name={pm[1]} />{pm[2] && <> <ArrayPortLink array={pm[1]} port={pm[2]} /></>}</>;
  // "NetApp LIF 20:03:00:a0:98:6e:00:42" is cut at laptop width: keep the last bytes, full WWPN on hover.
  return <>{p.Attached.replace(/\b(?:[0-9a-f]{2}:){7}[0-9a-f]{2}\b/i, (w) => `…${w.slice(-5)}`)}</>;
}

const hTx = "TxWait: share of the last 15 minutes the switch had frames for this port but the device gave no buffer credits to take them";
const hRx = "RxWait: share of the last 15 minutes the switch held credits back from this device, because its own buffers were full";
const hBusy = "Link use, share of line rate, last 15 minutes";
const hLoss = "Credit loss: times in the last 24 hours the link ran out of buffer credits for so long that the switch reset it";
const hPeak = "TxWait in the worst 15 minutes of the last 24 hours";

/** The congestion table, shared by this page and the switch page's Congestion tab.
 *  noSwitch leaves the switch name out of the Port cell (one switch's table). */
export function CongestionTable({ rows, d, href = (sw, port) => `/fabric/${enc(sw)}?port=${enc(port)}`, noSwitch, th }:
  { rows: CongestedPort[]; d: Pick<CongestionResp, "UtilBad" | "UtilWarn"> & { NoTxWait?: string[] | null }; href?: (sw: string, port: string) => string; noSwitch?: boolean; th?: (id: string, label: string, first?: "" | "-", title?: string) => ReactNode }) {
  return (
    <div className="scroll">
      <table className="fixed cg-tbl cg-cong">
        <thead>
          {/* Plain words and the window in each header; the Cisco counter names stay in the hover. */}
          {th ? <tr>{th("port", "Port")}{th("to", "Connected to")}{th("cause", "Cause")}{th("tx", "Waiting, 15 min", "-", hTx)}{th("rx", "Held back, 15 min", "-", hRx)}{th("busy", "Busy, 15 min", "-", hBusy)}{th("loss", "Credit loss, 24 h", "-", hLoss)}{th("peak", "Worst wait, 24 h", "-", hPeak)}</tr>
            : <tr><th>Port</th><th>Connected to</th><th>Cause</th><th className="r" title={hTx}>Waiting, 15 min</th><th className="r" title={hRx}>Held back, 15 min</th><th className="r" title={hBusy}>Busy, 15 min</th><th className="r" title={hLoss}>Credit loss, 24 h</th><th className="r" title={hPeak}>Worst wait, 24 h</th></tr>}
        </thead>
        <tbody>
          {rows.map((p) => (
            <tr key={`${p.Switch}/${p.Port}`} title={p.Text}>
              <td className="mono cg-port"><Link to={href(p.Switch, p.Port)}>{noSwitch ? <span>{p.Port}</span> : <><span>{p.Switch}</span> <span>{p.Port}</span></>}</Link>{!noSwitch && <> <span className={p.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${p.Fabric}`}>{p.Fabric}</span></>}</td>
              <td className="cg-to" title={p.Drainer ? `${p.Attached}: ${p.Drainer}` : p.Attached}><AttachedCell p={p} />{p.Drainer && <span className="sub">{p.Drainer.startsWith("likely") && <span className="fz-sdot crit" aria-hidden="true" />}{p.Drainer}</span>}</td>
              <td><span className={`tag ${p.Cause === "slow-drain" ? "crit" : "warn"}`} title={causeWhy[p.Cause]}>{causeText[p.Cause] ?? p.Cause}</span></td>
              <td className={`r${p.TxWaitPct >= 10 ? " crit" : ""}`}>{txWaitText(p.TxWaitPct, !d.NoTxWait?.includes(p.Switch))}</td>
              <td className="r">{waitPct(p.RxWaitPct)}</td>
              <td className={`r${p.Util >= d.UtilBad ? " crit" : p.Util >= d.UtilWarn ? " warn" : ""}`}>{p.Util ? `${(Math.min(p.Util, 1) * 100).toFixed(0)}%` : "–"}</td>
              <td className={`r${p.CreditLoss ? " crit" : ""}`}>{p.CreditLoss ? num(Math.round(p.CreditLoss)) : "–"}</td>
              <td className="r">{waitPct(p.TxWaitPeak)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// Two views: congestion now, and the slow-drain protection coverage (?view=protection).
const congViews: [string, string][] = [["", "Now"], ["protection", "Protection"]];

function CongTabs({ view }: { view: string }) {
  const [, setSp] = useSearchParams();
  return (
    <div className="tabs" role="tablist" aria-label="Congestion views">
      {congViews.map(([v, l]) => (
        <button key={v} type="button" role="tab" aria-selected={view === v}
          onClick={() => setSp(v ? new URLSearchParams({ view: v }) : new URLSearchParams(), { replace: true })}>{l}</button>
      ))}
    </div>
  );
}

export function CongestionPage() {
  const [sp] = useSearchParams();
  const view = sp.get("view") === "protection" ? "protection" : "";
  if (view !== "protection") return <CongestionNow />;
  return (
    <div className="fz">
      <div className="fz-head cg-head">
        <div><h1>Congestion<small>slow-drain protection, last 30 days</small></h1><Purpose /></div>
        <CongTabs view={view} />
      </div>
      <StaleNote types={["mds"]} />
      <CongestionProtection />
    </div>
  );
}

// Fabric congestion: Cisco's culprit / victim reading of TxWait and RxWait.
function CongestionNow() {
  // "Show all" per section lives in the URL (?all=culprit,victim) so a shared link or Back keeps it.
  const [sp, setSp] = useSearchParams();
  const open = new Set((sp.get("all") ?? "").split(",").filter(Boolean));
  const all = (k: string) => open.has(k);
  const toggle = (k: string) => {
    const s = new Set(open);
    if (s.has(k)) s.delete(k); else s.add(k);
    const n = new URLSearchParams(sp);
    if (s.size) n.set("all", [...s].join(",")); else n.delete("all");
    setFilters(setSp, sp, n);
  };
  const [f, set] = useListFilters("", { fabric: "", sw: "", kind: "" });
  const q = useQuery({ queryKey: ["congestion"], queryFn: ({ signal }) => api<CongestionResp>("/api/fabric/congestion", signal), refetchInterval: 60_000 });
  if (q.isPending) return <Loading what="fabric congestion" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  // Each filter's options count under the others: Fabric B leaves only B's switches, a switch only its kinds.
  const filters: RowFilters<CongestionResp["Ports"][number]> = {
    fabric: f.fabric && ((p) => p.Fabric === f.fabric),
    sw: f.sw && ((p) => p.Switch === f.sw),
    kind: f.kind && ((p) => p.Kind === f.kind),
    q: f.q && ((p) => matchText(f.q, p.Switch, p.Port, p.Attached, p.Host, causeText[p.Cause], p.Text)),
  };
  const matched = sortRows(d.Ports.filter((p) => Object.values(filters).every((t) => !t || t(p))), f.sort, congSort);
  // The headline follows the fabric chip, so "Fabric A: 70 congestion ports" on the Fabric page lands on 70 here.
  const nRole = (r: CongestedPort["Role"]) => d.Ports.filter((p) => p.Role === r && (!f.fabric || p.Fabric === f.fabric)).length;
  const th = (id: string, label: string, first: "" | "-" = "", title?: string) => <SortTh id={id} sort={f.sort} onSort={(v) => set({ sort: v })} first={first} title={title} className={["port", "to", "cause"].includes(id) ? undefined : "r"}>{label}</SortTh>;
  return (
    <div className="fz">
      <div className="fz-head cg-head">
        <div><h1>Congestion<small>{d.Ports.length ? `${num(nRole("culprit"))} culprit${nRole("culprit") === 1 ? "" : "s"} · ${num(nRole("spreading"))} spreading · ${num(nRole("victim"))} victim${nRole("victim") === 1 ? "" : "s"}${f.fabric ? ` in fabric ${f.fabric}` : ""}` : "no congestion"}, last 15 min</small></h1><Purpose /></div>
        <CongTabs view="" />
      </div>
      <StaleNote types={["mds"]} />
      <details className="fz-how">
        <summary>How to read it</summary>
        <ul className="fz-expl">
          <li><b>Waiting (TxWait)</b>: share of time the switch had frames for the port but the device gave no buffer credits to take them. On a device port, that device is the slow one: <b>slow drain</b>, a device that reads its frames too slowly and holds up the switch buffers that other devices share.</li>
          <li><b>Held back (RxWait)</b>: time the switch held credits back. On a device port, the device is a victim. On an ISL, either means congestion is spreading.</li>
          <li>Waiting counts from {d.TxWaitWarn}% of the time. Busy link: waiting on a link over {(d.UtilWarn * 100).toFixed(0)}% busy, or any link over {(d.UtilBad * 100).toFixed(0)}%. As in Cisco's MDS congestion guide.</li>
          <li><b>Credit loss</b>: the device gave no credits for so long that the switch reset the link. Hosts see path errors.</li>
        </ul>
      </details>
      {d.Errors?.length ? <p className="note warn">Some counters are missing: <ErrText list={d.Errors} /></p> : null}
      {!d.RxWait && <p className="note">No switch reports RxWait (needs NX-OS 8.5+). Victims show only if they also wait to send.</p>}
      {d.NoTxWait?.length ? <p className="note warn">Slow drain is not measured on {d.NoTxWait.join(", ")}: {d.NoTxWait.length > 1 ? "they report" : "it reports"} no TxWait (no JSON for show interface counters detailed on its NX-OS release). Only busy ports are checked there.</p> : null}
      {!d.Ports.length && (
        <section className="pn cg-empty">
          <p>No congestion{d.NoTxWait?.length ? " found" : ""}. No port waits for credits or runs over {(d.UtilBad * 100).toFixed(0)}% busy. Port errors are on <Link to="/fabric">Fabrics and zones</Link>.</p>
        </section>
      )}
      {d.Ports.length > 0 && (
        <ListFilters f={f} set={set} clear={["fabric", "sw", "kind"]} className="solo" placeholder="Switch, port or attached"
          count={matched.length !== d.Ports.length ? `${num(matched.length)} of ${num(d.Ports.length)} match` : undefined}>
          <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={facetOpts(d.Ports, filters, "fabric", (p) => p.Fabric, { label: (k) => `Fabric ${k}`, selected: f.fabric, byName: true })} />
          <Select size="sm" label="Switch" prefix="Switch" value={f.sw} onChange={(v) => set({ sw: v })} options={facetOpts(d.Ports, filters, "sw", (p) => p.Switch, { all: "All", selected: f.sw })} />
          <Select size="sm" label="Attached" prefix="Attached" value={f.kind} onChange={(v) => set({ kind: v })} options={facetOpts(d.Ports, filters, "kind", (p) => p.Kind, { label: (k) => kindText[k] ?? k, all: "All", selected: f.kind })} />
        </ListFilters>
      )}
      {d.Ports.length > 0 && !matched.length && <section className="pn cg-empty"><p>No port matches these filters.</p></section>}
      {congestionRoles.map(({ role, title, note }) => {
        const rows = matched.filter((p) => p.Role === role);
        if (!rows.length) return null;
        return (
          <section key={role} className="pn fadein" aria-label={title}>
            <div className="ph"><h2>{title}<span className="count">{num(rows.length)}</span></h2><span className="note">{note}</span></div>
            <CongestionTable rows={rows.slice(0, all(role) ? 500 : 12)} d={d} th={th} />
            {rows.length > 12 && (
              <div className="fz-pager">
                <span>{all(role) ? `${num(Math.min(rows.length, 500))} of ${num(rows.length)}` : `12 of ${num(rows.length)}`}</span>
                <button type="button" className="btn xs" aria-expanded={all(role)} onClick={() => toggle(role)}>{all(role) ? "Fewer" : `Show all ${num(Math.min(rows.length, 500))}`}</button>
              </div>
            )}
          </section>
        );
      })}
      <LogEvents params={{ kind: "pmon,credit-loss,fpin" }} title="Port-monitor trips, credit loss and FPIN (syslog)" what="the fabrics" />
    </div>
  );
}
