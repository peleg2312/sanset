// The switch page's ISLs: one row per port-channel with its member ports folded under it (each member
// once), then the ISL ports in no port-channel. A member that carries more than its share is marked
// (peer outlier "pc-member", docs/portchannel.md).
import { Fragment, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, type PortChannel, type SwitchPort } from "../api";
import type { Outliers } from "./Analysis";

const isUp = (st: string) => ["up", "trunking"].includes(st.toLowerCase());

export function IslTable({ sw, list, known, isls, state, label, far, farOf, href }: {
  sw: string; list: PortChannel[]; known: boolean; isls: SwitchPort[];
  /** The fabric page's port state ("errors", "down", ...) per port. */
  state: (port: string) => string | undefined; label: Record<string, string>;
  far: string; href: (port: string) => string;
  /** The far switch and port of an ISL from "show topology" (docs/fabric-map.md), when read. */
  farOf?: (port: string) => { sw: string; port: string } | undefined;
}) {
  // Same query as Home's "Odd one out" card: usually cached already.
  const oq = useQuery({ queryKey: ["outliers"], queryFn: ({ signal }) => api<Outliers>("/api/outliers", signal), retry: false, staleTime: 60_000 });
  const uneven = new Map((oq.data?.Outliers ?? []).filter((o) => o.Kind === "pc-member" && o.Group.startsWith(sw + " ")).map((o) => [o.Group.slice(sw.length + 1), o]));
  const [open, setOpen] = useState<Record<string, boolean>>({});
  const byPort = new Map(isls.map((p) => [p.Port, p]));
  const members = new Set(list.flatMap((pc) => (pc.Members ?? []).map((m) => m.Port)));
  const single = isls.filter((p) => !members.has(p.Port) && !list.some((pc) => pc.Name === p.Port));
  const bad = (st?: string) => !!st && st !== "ok" && st !== "unused";
  const pill = (port: string, linkState: string) => {
    const st = state(port);
    return <>
      {isUp(linkState) ? linkState : <span className="crit">{linkState || "unknown"}</span>}
      {bad(st) && <span className={`tag ${st === "busy" || st === "drain" ? "warn" : "crit"}`} style={{ marginLeft: 6 }}>{label[st!] ?? st}</span>}
    </>;
  };
  const hot = (port: string, linkState: string) => !isUp(linkState) || ["errors", "down", "flap"].includes(state(port) ?? "");
  const showFar = !!far || !!farOf;
  const farCell = (port: string) => {
    const x = farOf?.(port);
    if (x) return <td><Link to={`/fabric/${enc(x.sw)}?tab=isls&port=${enc(x.port)}`}>{x.sw}</Link> <span className="mono note">{x.port}</span></td>;
    return showFar ? <td>{far ? <Link to={`/fabric/${enc(far)}?tab=isls`}>{far}</Link> : <span className="muted">–</span>}</td> : null;
  };
  const impact = (port: string) => <td className="n fz-act"><Link to={`/impact?kind=port&value=${enc(`${sw}/${port}`)}`}>Impact</Link></td>;
  if (!list.length && !single.length) return <p className="note fz-foot">No port in E or TE mode: this switch has no ISL.</p>;
  return (
    <div className="scroll">
      <table className="fz-isl">
        <thead><tr><th>ISL</th><th>State</th><th>Speed</th><th>Members</th>{showFar && <th>Far end</th>}<th /></tr></thead>
        <tbody>
          {list.map((pc) => {
            const ms = pc.Members ?? [];
            const o = uneven.get(pc.Name);
            const sick = ms.some((m) => hot(m.Port, m.State) || bad(state(m.Port)));
            const shown = open[pc.Name] ?? (sick || !!o);
            const down = ms.filter((m) => !isUp(m.State)).length;
            return (
              <Fragment key={pc.Name}>
                <tr className={hot(pc.Name, pc.State) || sick ? "hot" : undefined}>
                  <td className="mono"><Link to={href(pc.Name)}>{pc.Name}</Link></td>
                  <td>{pill(pc.Name, pc.State || byPort.get(pc.Name)?.State || "")}</td>
                  <td title="A port-channel's speed is its links that are up times their speed; its traffic is their sum">{pc.Speed || byPort.get(pc.Name)?.Speed || "–"}{ms.length > 0 && ms[0].Speed ? <span className="note"> ({ms.length - down} × {ms[0].Speed})</span> : null}</td>
                  <td>
                    <button type="button" className="btn xs" aria-expanded={shown} onClick={() => setOpen({ ...open, [pc.Name]: !shown })}>
                      {ms.length} member{ms.length === 1 ? "" : "s"}{down ? `, ${down} down` : ""} <span className={`fz-chev${shown ? " on" : ""}`} />
                    </button>
                    {o && <span className="tag warn" style={{ marginLeft: 6 }} title={o.Next}>uneven: {o.Member.slice(sw.length + 1)} at {Math.round(o.Value)}%, others {Math.round(o.PeerMedian)}%</span>}
                  </td>
                  {farCell(pc.Name)}
                  {impact(pc.Name)}
                </tr>
                {shown && ms.map((m) => (
                  <tr key={m.Port} className={`fz-isl-m${hot(m.Port, m.State) ? " hot" : ""}`}>
                    <td className="mono"><Link to={href(m.Port)}>{m.Port}</Link></td>
                    <td>{pill(m.Port, m.State)}{o && o.Member === `${sw} ${m.Port}` && <span className="tag warn" style={{ marginLeft: 6 }}>carries more</span>}</td>
                    <td>{m.Speed || "–"}</td>
                    <td className="note">member of {pc.Name}</td>
                    {showFar && <td />}
                    <td />
                  </tr>
                ))}
              </Fragment>
            );
          })}
          {single.map((p) => (
            <tr key={p.Port} className={hot(p.Port, p.State) ? "hot" : undefined}>
              <td className="mono"><Link to={href(p.Port)}>{p.Port}</Link></td>
              <td>{pill(p.Port, p.State)}</td>
              <td>{p.Speed || "–"}</td>
              <td className="note">{p.Mode || "E"} port, no port-channel</td>
              {farCell(p.Port)}
              {impact(p.Port)}
            </tr>
          ))}
        </tbody>
      </table>
      {!known && <p className="note fz-foot">Members not read yet: this snapshot came before SANset read show port-channel database.</p>}
    </div>
  );
}
