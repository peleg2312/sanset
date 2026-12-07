import { useState } from "react";
import { Link } from "react-router-dom";
import { arrayLabel, enc, latState, ms, num, type Cause, type Estate } from "../api";
import { Sev } from "./Sev";

export function causeTitle(c: Cause) {
  return c.Kind === "group"
    ? <><b>Storage group {c.Group} on {arrayLabel(c.Array)}</b> at {ms(c.Now)} write, normal {ms(c.Normal)}</>
    : <><b>Host side on {c.Host}</b>: the VMs are slow but no storage group on their path is</>;
}

export function Causes({ e, limit = 6 }: { e: Estate; limit?: number }) {
  const causes = e.Causes ?? [];
  const [all, setAll] = useState(false);
  if (!causes.length) return null;
  const shown = all ? causes : causes.slice(0, limit);
  return (
    <section className="pn" aria-labelledby="causes-h">
      <div className="ph">
        <h2 id="causes-h">{num(e.SlowTotal)} slow VM{e.SlowTotal === 1 ? "" : "s"}, {causes.length} cause{causes.length === 1 ? "" : "s"}</h2>
        <span className="note">Slow VMs grouped by the hop that is off normal. Fix a cause, not each VM.</span>
      </div>
      <ol className="probs" style={{ paddingTop: 0 }}>
        {shown.map((c) => {
          const crit = c.Kind === "group" && latState(c.Now, c.Normal, e.SlowMs, e.SlowRatio) === "crit";
          const first = (c.VMs ?? [])[0];
          return (
            <li key={c.Key} style={{ gridTemplateColumns: "96px minmax(0,1fr) auto auto" }}>
              <Sev s={crit ? "crit" : "warn"} />
              <span>
                {causeTitle(c)}
                <span style={{ display: "block", marginTop: 4 }}>
                  {(c.VMs ?? []).slice(0, 8).map((r) => <Link key={r} className="chip" to={`/vms/${enc(r.split("/")[0])}/${enc(r.split("/")[1])}`}>{r.split("/")[1]}</Link>)}
                  {c.Count > 8 && <span className="note">and {num(c.Count - 8)} more</span>}
                </span>
              </span>
              <b style={{ whiteSpace: "nowrap" }}>{num(c.Count)} VM{c.Count === 1 ? "" : "s"}</b>
              {first ? <Link className="btn" to={`/vms/${enc(first.split("/")[0])}/${enc(first.split("/")[1])}`}>Open cause</Link> : <span />}
            </li>
          );
        })}
      </ol>
      {causes.length > limit && <div style={{ padding: "0 20px 14px" }}><button type="button" className="linkish" onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${causes.length} causes`}</button></div>}
    </section>
  );
}
