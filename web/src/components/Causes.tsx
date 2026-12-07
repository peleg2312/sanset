import { useState } from "react";
import { Link } from "react-router-dom";
import { arrayLabel, enc, latState, ms, num, type Cause, type Estate } from "../api";
import { Sev } from "./Sev";

export function causeTitle(c: Cause) {
  return c.Kind === "group"
    ? <><b>Storage group {c.Group} on {arrayLabel(c.Array)}</b> at {ms(c.Now)} write, normal {ms(c.Normal)}</>
    : <><b>Host side on {c.Host}</b>: the VMs are slow but no storage group on their path is</>;
}

/** Slow VMs grouped by cause: one compact row per cause, its VMs as chips on one line. */
export function Causes({ e, limit = 6 }: { e: Estate; limit?: number }) {
  const causes = e.Causes ?? [];
  const [all, setAll] = useState(false);
  if (!causes.length) return null;
  const shown = all ? causes : causes.slice(0, limit);
  return (
    <section className="pn vml-causes" aria-labelledby="causes-h">
      <div className="ph">
        <h2 id="causes-h">Slow VMs by cause<span className="count">{num(e.CausesTotal ?? causes.length)}</span></h2>
        {causes.length > limit && (
          <button type="button" className="linkish" aria-expanded={all} onClick={() => setAll(!all)}>{all ? "Show top " + limit : (e.CausesTotal ?? 0) > causes.length ? `Show top ${causes.length}` : `Show all ${causes.length}`}</button>
        )}
      </div>
      <ol className="vml-clist">
        {shown.map((c) => {
          const crit = c.Kind === "group" && latState(c.Now, c.Normal, e.SlowMs, e.SlowRatio) === "crit";
          const first = (c.VMs ?? [])[0];
          return (
            <li key={c.Key}>
              <Sev s={crit ? "crit" : "warn"} compact />
              <span className="ct">
                <span>{causeTitle(c)}</span>
                <span className="chips">
                  {(c.VMs ?? []).slice(0, 8).map((r) => <Link key={r} className="chip" to={`/vms/${enc(r.split("/")[0])}/${enc(r.split("/")[1])}`}>{r.split("/")[1]}</Link>)}
                </span>
              </span>
              <span className="cnt">{num(c.Count)} VM{c.Count === 1 ? "" : "s"}</span>
              {first ? <Link className="btn xs" to={`/vms/${enc(first.split("/")[0])}/${enc(first.split("/")[1])}`} aria-label={`Open cause: ${c.Kind === "group" ? c.Group : c.Host}`}>Open</Link> : <span />}
            </li>
          );
        })}
      </ol>
    </section>
  );
}
