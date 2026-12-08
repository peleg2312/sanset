import "./storage.css";
import "./fabric.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, bytes, enc, ms, num, ratio, type Consumer, type NeighboursResp, type Resource } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";

const kindText: Record<Resource["Kind"], string> = { array: "Array pool", director: "FE director", port: "FE port", pool: "PowerFlex pool" };

/** PowerMax serials read best as their last digits. */
function sys(r: { System: string }, platform: string): string {
  return platform === "powermax" ? `PMAX …${r.System.slice(-4)}` : r.System;
}

function iops(v: number): string {
  return v >= 10000 ? `${(v / 1000).toFixed(0)}k` : v >= 1000 ? `${(v / 1000).toFixed(1)}k` : v.toFixed(0);
}

/** "FA-1D … FA-8D (8)" for a long list of directors or ports. */
function idText(id: string, kind: string): string {
  const ids = id.split(", ");
  return ids.length > 3 ? `${ids[0]} … ${ids[ids.length - 1]} (${ids.length} ${kind}s)` : id;
}

function times(now: number, normal: number): string {
  return normal > 0 ? ratio(now / normal) : "";
}

function stressText(r: Resource): string {
  const s = r.Stress;
  if (!s) return "";
  if (s.Unit === "%") return `${s.Now.toFixed(0)}% busy`;
  if (s.Unit === "ms") return s.Normal > 0 ? `${ms(s.Now)} ${ratio(s.Now / s.Normal)} normal` : ms(s.Now);
  return `${bytes(s.Now)}/s rebuild`;
}

/** The server writes "3.5x its normal"; the app writes "×3.5 normal" everywhere else. */
function verdictText(v: string): string {
  return v.replace(/(\d+(?:\.\d+)?)x its normal/g, "×$1 its normal").replace(/(\d+(?:\.\d+)?)x\b/g, "×$1");
}

function name(c: Consumer) {
  const label = c.ID;
  if (c.Kind === "sg") return <Link to={`/luns?group=${enc(`${c.System}/${c.ID}`)}`}>{label}</Link>;
  // PowerFlex volume names repeat across systems: the link names both.
  return <Link to={`/luns?pfvolume=${enc(`${c.System}/${c.ID}`)}`}>{label}</Link>;
}

// Noisy neighbours: shared array resources under stress, the storage groups
// or volumes that grew into them, and the ones slowed down.
export function NeighboursPage() {
  const q = useQuery({ queryKey: ["neighbours"], queryFn: ({ signal }) => api<NeighboursResp>("/api/neighbours", signal), refetchInterval: 60_000 });
  if (q.isPending) return <Loading what="shared resources" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const rs = d.Resources ?? [];
  const hurt = rs.reduce((a, r) => a + r.VictimsTotal, 0);
  return (
    <>
      <div className="st-head">
        <div><h1>Noisy neighbours<small>{rs.length ? `${rs.length} busy · ${num(hurt)} slowed` : "nothing busy"}</small></h1><Purpose /></div>
        <details className="how rp-how">
          <summary>How it's measured</summary>
          <p>Last 15 minutes. Grew: IOPS {d.IOPSJump}× its 7-day normal and 1,000 above it. Slowed: writes over {d.SlowMs} ms and {d.SlowRatio}× normal.</p>
          <p>
            Looked at {num(d.Groups)} storage groups on {num(d.Arrays)} arrays and {num(d.Pools)} PowerFlex pools. Directors and ports come from zoning: the array ports each group's hosts are zoned to
            {d.Unmapped ? ` (${num(d.Unmapped)} groups not zoned to ESXi hosts count on their array only)` : ""}.
          </p>
        </details>
      </div>
      <StaleNote types={["aria", "unisphere", "powerflex"]} />
      {d.Errors?.length ? <p className="note warn">Some numbers are missing: {d.Errors.join("; ")}</p> : null}
      {!rs.length && (
        <section className="pn nb-empty">
          <p>Nothing to do. No shared port, director or pool is busy and slowing others.</p>
          <p className="note">Looked at {num(d.Groups)} storage groups on {num(d.Arrays)} arrays and {num(d.Pools)} PowerFlex pools.</p>
        </section>
      )}
      {rs.map((r) => <ResourceCard key={`${r.Kind}/${r.System}/${r.ID}`} r={r} />)}
    </>
  );
}

function ResourceCard({ r }: { r: Resource }) {
  const bad = r.Stress?.Bad;
  const grew = r.Greedy.length > 0;
  const users = grew ? r.Greedy : r.Top;
  return (
    <section className="pn nb-card fadein" aria-label={`${kindText[r.Kind]} ${r.ID}`}>
      <div className="ph">
        <h2>
          <span className="nb-kind">{kindText[r.Kind]}</span> {sys(r, r.Platform)}{r.ID ? <span title={r.ID}> · {idText(r.ID, r.Kind)}</span> : ""}
        </h2>
        <span style={{ display: "inline-flex", gap: 8, alignItems: "center" }}>
          {r.Stress && <span className={`tag ${bad ? "crit" : "warn"}`} title={r.Stress.Unit === "ms" ? `Normal ${ms(r.Stress.Normal)}` : undefined}>{stressText(r)}</span>}
          {/* Next step: when it started, and who else on the array is off normal. */}
          <Link className="btn xs" to={`/heatmap?array=${enc(r.System)}`} title={`Latency heatmap of ${sys(r, r.Platform)}`}>Heatmap</Link>
        </span>
      </div>
      {/* The "(92% busy)" aside repeats the pill beside the title. */}
      <p className="nb-verdict">{r.Stress?.Unit === "%" ? verdictText(r.Verdict).replace(/\s*\(\d+% busy\)/, "") : verdictText(r.Verdict)}</p>
      <div className="nb-cols">
        <div>
          <h3>{grew ? "Grew: the likely cause" : "Biggest users now"}<small>{num(r.Members)} {r.Platform === "powermax" ? "group" : "volume"}{r.Members === 1 ? " uses" : "s share"} it · {iops(r.IOPS)} IOPS</small></h3>
          <table className="fixed nb-tbl">
            <colgroup><col style={{ width: "38%" }} /><col style={{ width: "22%" }} /><col style={{ width: "14%" }} /><col style={{ width: "13%" }} /><col style={{ width: "13%" }} /></colgroup>
            <thead><tr><th>{r.Platform === "powermax" ? "Storage group" : "Volume"}</th><th className="r">IOPS</th><th className="r">Normal</th><th className="r">Share</th><th className="r">VMs</th></tr></thead>
            <tbody>
              {users.map((c) => (
                <tr key={c.ID}>
                  <td>{name(c)}</td>
                  <td className="r"><b>{iops(c.IOPS)}</b>{grew && <span className="nb-x warn"> {times(c.IOPS, c.IOPSNormal)}</span>}</td>
                  <td className="r muted">{iops(c.IOPSNormal)}</td>
                  <td className="r">{(c.Share * 100).toFixed(0)}%</td>
                  <td className="r">{c.VMs ? num(c.VMs) : "–"}</td>
                </tr>
              ))}
              {!users.length && <tr><td colSpan={5} className="muted">No I/O numbers yet.</td></tr>}
            </tbody>
          </table>
        </div>
        <div>
          <h3>Slowed: who suffers<small>{r.VictimsTotal > r.Victims.length ? `worst ${r.Victims.length} of ${num(r.VictimsTotal)}` : r.VictimsTotal ? `${num(r.VictimsTotal)}` : "none"}</small></h3>
          <table className="fixed nb-tbl">
            <colgroup><col style={{ width: "40%" }} /><col style={{ width: "28%" }} /><col style={{ width: "18%" }} /><col style={{ width: "14%" }} /></colgroup>
            <thead><tr><th>{r.Platform === "powermax" ? "Storage group" : "Volume"}</th><th className="r" title="Write latency, last 15 minutes">Write</th><th className="r">Normal</th><th className="r">VMs</th></tr></thead>
            <tbody>
              {r.Victims.map((c) => (
                <tr key={c.ID}>
                  <td>{name(c)}</td>
                  <td className="r"><b className="crit">{ms(c.LatMs)}</b><span className="nb-x"> {times(c.LatMs, c.LatNormal)}</span></td>
                  <td className="r muted">{ms(c.LatNormal)}</td>
                  <td className="r">{c.VMs ? num(c.VMs) : "–"}</td>
                </tr>
              ))}
              {!r.Victims.length && <tr><td colSpan={4} className="muted">Nothing slower than normal yet.</td></tr>}
            </tbody>
          </table>
        </div>
      </div>
      {r.Stress?.Note && <p className="note nb-foot">{r.Stress.Note}</p>}
    </section>
  );
}
