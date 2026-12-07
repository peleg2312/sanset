import { useState } from "react";
import { Link } from "react-router-dom";
import { arrayLabel, enc, latState, ms, num, ratio, type Cause, type Estate } from "../api";
import { Sev } from "./Sev";

// Short enough to stay whole on a 1180 px laptop: group, array, write now and how far off normal.
export function causeTitle(c: Cause, crit = true) {
  return c.Kind === "group"
    ? <><Link className="cz-group" to={`/luns?group=${enc(`${c.Array}/${c.Group}`)}`} title="This storage group's LUNs"><b>{c.Group}</b></Link> <span className="muted">{arrayLabel(c.Array)}</span> <b className={crit ? "crit" : "warn"}>{ms(c.Now)}</b> write{c.Now != null && c.Normal ? <span className="lat-x" title={`Normal ${ms(c.Normal)}`}>{ratio(c.Now / c.Normal)}</span> : null}</>
    : <><b>Host side, {c.Host}</b> <span className="muted">no slow storage group on the path</span></>;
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
        <h2 id="causes-h">Slow VMs by cause<span className="count">{num(e.CausesTotal ?? causes.length)} cause{(e.CausesTotal ?? causes.length) === 1 ? "" : "s"}</span></h2>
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
                <span>{causeTitle(c, crit)}</span>
                <span className="chips">
                  {(c.VMs ?? []).slice(0, 8).map((r) => <Link key={r} className="chip" to={`/vms/${enc(r.split("/")[0])}/${enc(r.split("/")[1])}`}>{r.split("/")[1]}</Link>)}
                </span>
              </span>
              <Link className="cnt cz-cnt" to={`/vms?slow=1&cause=${enc(c.Key)}`} title="List only these slow VMs">{num(c.Count)} VM{c.Count === 1 ? "" : "s"}</Link>
              {first ? <Link className="btn xs" to={`/vms/${enc(first.split("/")[0])}/${enc(first.split("/")[1])}`} title={`Open ${first.split("/")[1]}`} aria-label={`Open VM ${first.split("/")[1]}`}>Open</Link> : <span />}
            </li>
          );
        })}
      </ol>
    </section>
  );
}
