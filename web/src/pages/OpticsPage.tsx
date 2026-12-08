import type { ReactNode } from "react";
import "./fabric.css";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, refLink, type OpticPort, type OpticsResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { ListFilters, useListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { Select, optsFrom } from "../components/Select";
import { SortTh, sortRows } from "../components/SortTh";
import { matchText } from "../components/listFilter";

const opticSort: Record<string, (p: OpticPort) => string | number> = {
  port: (p) => `${p.Switch} ${p.Port}`, to: (p) => p.Attached, rx: (p) => p.RxDBm, drop: (p) => (p.RxNormal ? -p.RxDrop : NaN),
  margin: (p) => (p.RxWarnLo ? p.RxMargin : NaN), tx: (p) => p.TxDBm, temp: (p) => p.TempC || NaN, crc: (p) => p.CRC24h,
};
import { setFilters } from "../components/urlState";

const states: { state: OpticPort["State"]; title: string; note: string }[] = [
  { state: "bad", title: "Failing", note: "below the alarm level: link down or about to drop" },
  { state: "weak", title: "Weak", note: "below the warning level: expect CRC errors" },
  { state: "dropping", title: "Dropping", note: "still OK, but lower than last week" },
];

// A true minus, as in the "vs 7 days" and "Margin" columns beside it.
export function dbm(v: number) {
  const t = v.toFixed(1);
  return t.startsWith("-") && t !== "-0.0" ? `−${t.slice(1)}` : t.replace("-", "");
}

function attached(p: OpticPort) {
  if (p.Kind === "host" && p.Host) {
    return <Link to={refLink("host", p.Host)}>{p.Attached}</Link>;
  }
  return <>{p.Attached}</>;
}

/** One switch port's link on the optics and congestion tables; the switch page passes its own (keeps its tab). */
export type PortHref = (sw: string, port: string) => string;
const portHref: PortHref = (sw, port) => `/fabric/${enc(sw)}?port=${enc(port)}`;

/** The optics table, shared by this page and the switch page's Optics tab (rows of any state, problems first).
 *  noSwitch leaves the switch name out of the Port cell (one switch's table). */
type Th = (id: string, label: string, first?: "" | "-", title?: string) => ReactNode;
// th: sortable headers (the Optics page); without it plain headers (the switch page).
export function OpticsTable({ rows, href = portHref, noSwitch, th }: { rows: OpticPort[]; href?: PortHref; noSwitch?: boolean; th?: Th }) {
  return (
    <div className="scroll">
      <table className="fixed cg-tbl op-tbl">
        <thead>
          <tr>
            {th ? <>
              {th("port", "Port")}{th("to", "Connected to")}{th("rx", "Rx dBm", "", "Received light now")}
              {th("drop", "vs 7 days", "", "Against its median of the last 7 days")}
              {th("margin", "Margin", "", "Distance to the optic's own low warning level; negative is below it")}
              {th("tx", "Tx dBm", "", "Transmitted light now")}{th("temp", "Temp", "-")}{th("crc", "CRC 24h", "-", "CRC errors, last 24 hours")}
            </> : <>
            <th>Port</th><th>Connected to</th><th className="r" title="Received light now">Rx dBm</th>
            <th className="r" title="Against its median of the last 7 days">vs 7 days</th>
            <th className="r" title="Distance to the optic's own low warning level; negative is below it">Margin</th>
            <th className="r" title="Transmitted light now">Tx dBm</th><th className="r">Temp</th><th className="r" title="CRC errors, last 24 hours">CRC 24h</th>
            </>}
          </tr>
        </thead>
        <tbody>
          {rows.map((p) => (
            <tr key={`${p.Switch}/${p.Port}`} title={p.Text || undefined}>
              <td className="mono"><Link to={href(p.Switch, p.Port)}>{noSwitch ? p.Port : `${p.Switch} ${p.Port}`}</Link>{!noSwitch && <> <span className={p.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${p.Fabric}`}>{p.Fabric}</span></>}{noSwitch && p.State !== "ok" && <> <span className={`tag ${p.State === "dropping" ? "warn" : "crit"}`}>{stateWord[p.State]}</span></>}</td>
              <td title={p.Attached}>{attached(p)}</td>
              <td className={`r ${p.State === "ok" ? "" : p.State === "dropping" ? "op-warn" : "op-bad"}`}>{dbm(p.RxDBm)}</td>
              <td className="r">{p.RxNormal ? (p.RxDrop >= 0.5 ? `−${p.RxDrop.toFixed(1)} dB` : <span className="muted" title={`Within 0.5 dB of its 7-day median (${p.RxDrop > 0 ? "−" : ""}${Math.abs(p.RxDrop).toFixed(1)} dB)`}>steady</span>) : "–"}</td>
              <td className={`r${p.RxWarnLo && p.RxMargin <= 0 ? " op-bad" : ""}`}>{p.RxWarnLo ? `${p.RxMargin > 0 ? "+" : "−"}${Math.abs(p.RxMargin).toFixed(1)} dB` : "–"}</td>
              <td className="r">{dbm(p.TxDBm)}</td>
              <td className="r">{p.TempC ? `${p.TempC.toFixed(0)} °C` : "–"}</td>
              <td className={`r ${p.CRC24h ? "op-bad" : ""}`}>{p.CRC24h ? num(p.CRC24h) : "–"}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

const stateWord: Record<string, string> = { bad: "Failing", weak: "Weak", dropping: "Dropping" };

// SFP optics: Rx/Tx light levels against each optic's own limits and its own normal.
export function OpticsPage() {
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
  const [f, set] = useListFilters("", { fabric: "", sw: "" });
  const q = useQuery({ queryKey: ["optics"], queryFn: ({ signal }) => api<OpticsResp>("/api/fabric/optics", signal), refetchInterval: 300_000 });
  if (q.isPending) return <Loading what="optics" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const problems = d.Bad + d.Weak + d.Dropping;
  const flagged = d.Ports.filter((p) => p.State !== "ok");
  const matched = sortRows(flagged.filter((p) => (!f.fabric || p.Fabric === f.fabric) && (!f.sw || p.Switch === f.sw) && matchText(f.q, p.Switch, p.Port, p.Attached, p.Host, p.Text)), f.sort, opticSort);
  const th = (id: string, label: string, first: "" | "-" = "", title?: string) => <SortTh id={id} sort={f.sort} onSort={(v) => set({ sort: v })} first={first} title={title} className={id === "port" || id === "to" ? undefined : "r"}>{label}</SortTh>;
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Optics<small>{problems ? `${num(problems)} of ${num(d.Total)} need a look` : d.Total ? `${num(d.Total)} optics, all fine` : "no readings yet"}, read hourly</small></h1><Purpose /></div>
      </div>
      <StaleNote types={["mds"]} />
      <details className="fz-how">
        <summary>How to read it</summary>
        <ul className="fz-expl">
          <li><b>Rx</b> is the light arriving from the far end; <b>Tx</b> is the switch's own optic. Both in dBm.</li>
          <li>Each optic is checked against its own warning and alarm levels, and against its own last 7 days (a drop of {d.DropDB} dB or more).</li>
          <li>A falling Rx usually means a dirty or bent fibre, a bad patch panel or a failing optic at the far end. Clean the fibre first; replace the optic if Rx stays low.</li>
        </ul>
      </details>
      {d.Errors?.length ? <p className="note warn">Some readings are missing: {d.Errors.join("; ")}</p> : null}
      {!d.Total && (
        <section className="pn cg-empty">
          <p>No optic readings yet. They arrive within an hour.</p>
        </section>
      )}
      {d.Total > 0 && !problems && (
        <section className="pn cg-empty">
          <p>Every optic is above its warning level and within {d.DropDB} dB of its normal.</p>
        </section>
      )}
      {flagged.length > 0 && (
        <ListFilters f={f} set={set} clear={["fabric", "sw"]} className="solo" placeholder="Switch, port or attached"
          count={matched.length !== flagged.length ? `${num(matched.length)} of ${num(flagged.length)} match` : undefined}>
          <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={optsFrom(flagged, (p) => p.Fabric).sort((a, b) => a.value.localeCompare(b.value)).map((o) => ({ ...o, label: `Fabric ${o.value}` }))} />
          <Select size="sm" label="Switch" prefix="Switch" value={f.sw} onChange={(v) => set({ sw: v })} options={optsFrom(flagged, (p) => p.Switch, undefined, "All")} />
        </ListFilters>
      )}
      {flagged.length > 0 && !matched.length && <section className="pn cg-empty"><p>No optic matches these filters.</p></section>}
      {states.map(({ state, title, note }) => {
        const rows = matched.filter((p) => p.State === state);
        if (!rows.length) return null;
        const shown = all(state) ? Math.min(rows.length, 500) : Math.min(rows.length, 12);
        return (
          <section key={state} className="pn fadein" aria-label={title}>
            <div className="ph"><h2>{title}<span className="count">{num(rows.length)}</span></h2><span className="note">{note}</span></div>
            <OpticsTable rows={rows.slice(0, shown)} th={th} />
            {rows.length > 12 && (
              <div className="fz-pager">
                <span>{num(shown)} of {num(rows.length)}</span>
                <button type="button" className="btn xs" aria-expanded={all(state)} onClick={() => toggle(state)}>{all(state) ? "Fewer" : `Show all ${num(Math.min(rows.length, 500))}`}</button>
              </div>
            )}
          </section>
        );
      })}
    </div>
  );
}
