import { useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { arrayLabel, enc, latState, ms, naLoneVolume, num, offNormal, ratio, refLink, refName, type Cause, type Estate } from "../api";
import { Sev } from "./Sev";
import { byImpact } from "../causeorder";
import { objectHref } from "../links";

const many = (n: number, one: string, more = `${one}s`) => `${num(n)} ${n === 1 ? one : more}`;

/** A cause in two short parts, for table cells: what, and where. */
export function causeName(c: Cause): [string, string] {
  switch (c.Kind) {
    case "director": return [`FE directors ${Math.round(c.Busy ?? 0)}% busy`, arrayLabel(c.Array)];
    case "writepend": return [`Cache write pending ${Math.round(c.Pending ?? 0)}%`, arrayLabel(c.Array)];
    case "srdf": return [`SRDF/S group ${c.Group}, ${ms(c.RDFTime ?? null)}`, arrayLabel(c.Array)];
    case "array": return [many(c.Objects ?? 0, "slow storage group"), arrayLabel(c.Array)];
    case "group": return [c.Group, arrayLabel(c.Array)];
    case "pool": return [`Pool ${c.Group}${c.Rebuilding ? ", rebuilding" : ""}`, `PowerFlex ${c.Array}`];
    case "aggr": {
      const lone = naLoneVolume(c); // one slow volume: its problem, not the aggregate's
      return [lone ? `Volume ${lone.volume}` : c.Group ? ((c.Objects ?? 0) > 1 ? `${c.Objects} slow volumes on ${c.Group}` : `Aggregate ${c.Group}`) : "Volumes", `NetApp ${c.Array}`];
    }
    case "fabric": return [c.Group === "slow-drain" ? "Slow drain" : "Busy host links", many(c.Objects ?? 0, "switch port")];
    case "fi": return [`UCS FI-${c.Group}: ${c.Items?.[0] ?? "uplinks"}`, c.Array];
  }
  return ["Host side", c.Host];
}

// Short enough to stay whole on a 1180 px laptop: what, where, write now and how far off normal.
export function causeTitle(c: Cause, crit = true) {
  const lat = c.Now != null ? <> <b className={crit ? "crit" : "warn"}>{ms(c.Now)}</b> write{offNormal(c.Now, c.Normal) ? <span className="lat-x" title={`Normal ${ms(c.Normal!)}`}>{ratio(c.Now / c.Normal!)}</span> : null}</> : null;
  if (c.Kind === "group") return <><Link className="cz-group" to={objectHref("sg", { array: c.Array, sg: c.Group })} title="Open this storage group"><b>{c.Group}</b></Link> <span className="muted">{arrayLabel(c.Array)}</span>{lat}</>;
  if (c.Kind === "host") return <><b>Host side, {c.Host}</b> <span className="muted">no slow storage on the path</span></>;
  const [what, where] = causeName(c);
  return <><b>{what}</b> <span className="muted">{where}</span>{c.Kind !== "fabric" && c.Kind !== "fi" && lat}</>;
}

/** Red for a saturated front end, a rebuild, slow drain or storage past the slow rule; amber for the rest. */
export function causeSev(c: Cause, e: Estate): "crit" | "warn" {
  if (c.Kind === "director" || c.Kind === "writepend" || c.Kind === "srdf" || c.Rebuilding || (c.Kind === "fabric" && c.Group === "slow-drain")) return "crit";
  if (c.Kind === "fi" && (c.Items?.[0] ?? "").startsWith("every uplink")) return "crit";
  if (c.Kind === "host" || c.Kind === "fabric" || c.Kind === "fi") return "warn";
  return latState(c.Now, c.Normal, e.SlowMs, e.SlowRatio) === "crit" ? "crit" : "warn";
}

/** Slow VMs grouped by cause: one compact row per cause, its VMs as chips on one line. */
export function Causes({ e, limit = 6 }: { e: Estate; limit?: number }) {
  // Critical first, then the most slow VMs: the default top rows hold the biggest problems (review F26).
  const causes = byImpact(e.Causes ?? [], (c) => causeSev(c, e) === "crit");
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
          const crit = causeSev(c, e) === "crit";
          return (
            <li key={c.Key}>
              <Sev s={crit ? "crit" : "warn"} compact />
              <span className="ct">
                <span>{causeTitle(c, crit)}</span>
                <Chips vms={c.VMs ?? []} count={c.Count} to={`/vms?slow=1&cause=${enc(c.Key)}`} />
              </span>
              {/* One next step per cause: list its VMs (each chip opens one VM). */}
              {c.Count > 0 ? <Link className="btn xs cnt cz-cnt" to={`/vms?slow=1&cause=${enc(c.Key)}`} title="List only these slow VMs">{num(c.Count)} VM{c.Count === 1 ? "" : "s"}</Link>
                : <span className="note cz-cnt" title="No VM on it is slow now, or its VMs have no latency numbers (Aria not read for their vCenter)">no slow VMs</span>}
            </li>
          );
        })}
      </ol>
    </section>
  );
}

/**
 * A cause's VMs as whole chips on one line, then "+N more": chips that do not fit wrap onto a hidden
 * second line (never cut in half), and N counts every VM not shown.
 */
function Chips({ vms, count, to }: { vms: string[]; count: number; to: string }) {
  const list = vms.slice(0, 8);
  const box = useRef<HTMLSpanElement>(null);
  const [fit, setFit] = useState(list.length);
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const measure = () => {
      const kids = [...el.children] as HTMLElement[];
      const top = kids[0]?.offsetTop ?? 0;
      setFit(kids.filter((k) => k.offsetTop === top).length);
    };
    // No measure here: reading offsetTop in a layout effect forces a layout in the middle of the commit
    // (~70 ms at 6x CPU on the VM list). The observer's first call comes after the browser's own layout
    // and before paint, so the count is right on the first frame and the read is free.
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [list.length]);
  const more = Math.max(0, count - Math.min(fit, list.length));
  return (
    <span className="chips cz-chips">
      <span ref={box} className="cz-wrap">
        {list.map((r, i) => <Link key={r} className="chip" to={refLink("vm", r)} tabIndex={i < fit ? undefined : -1}>{refName(r)}</Link>)}
      </span>
      {more > 0 && <Link className="cz-more" to={to} title="List only these slow VMs">+{num(more)} more</Link>}
    </span>
  );
}
