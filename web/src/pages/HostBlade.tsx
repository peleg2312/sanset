import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { fiLink, num, type BladeLink } from "../api";
import { hostBladeQ } from "../queries";
import { rateBytes } from "../format";
import { Term } from "../components/Term";

// The UCS blade side of each HBA (docs/ucs.md, "Server ports, IOMs and VIC"): the VIC's own count for the
// vHBA, the IOM host (backplane) port the blade is wired to, and the chassis' links (IOM to FI server port).
// The MDS never sees this segment, so a "one HBA slow" with clean switch ports is read here.

// Bytes per second, decimal, like every other rate in SANset ("242 Mb/s" in bits stood alone on the page).
const mbps = (bps?: number) => (bps == null ? "–" : rateBytes(bps) || "0 MB/s");
const pctText = (v?: number) => (v == null ? "–" : `${Math.round(v * 100)}%`);

function Errs({ v, title }: { v?: number; title: string }) {
  if (v == null) return <td className="n"><span className="muted" title="No counters (UCS Central keeps none)">–</span></td>;
  const r = Math.round(v);
  return <td className="n" title={title}><span className={r >= 10 ? "crit" : r >= 1 ? "warn" : "muted"}>{num(r)}</span></td>;
}

/** Per HBA on a UCS blade: VIC, IOM host port and chassis links. Hidden when no HBA is on a known UCS server. */
export function BladeLinksCard({ vc, name, enabled }: { vc: string; name: string; enabled: boolean }) {
  const q = useQuery({ ...hostBladeQ(vc, name), enabled });
  const links = q.data?.Links ?? [];
  if (!enabled || links.length === 0) return null;
  const stats = links.some((l) => l.StatsAvailable);
  return (
    <section className="pn" aria-labelledby="h-blade" data-testid="host-blade">
      <div className="ph"><h2 id="h-blade">Blade side of each HBA <small className="muted">UCS</small></h2><span className="note">adapter (VIC), IOM and the chassis' links to the <Term k="fi">FI</Term>: the part of the path the switch never sees</span></div>
      <div className="scroll">
        <table>
          <thead><tr>
            <th><Term k="hba">HBA</Term> and server</th>
            <th className="n" title="Errors and drops the VIC adapter counted on this vHBA, last hour">VIC errors 1h</th>
            <th className="n" title="This vHBA's traffic, in and out, 15 minutes (VIC counters)">VIC in / out</th>
            <th title="The IOM host port (backplane) the blade is wired to on this fabric">IOM host port</th>
            <th className="n" title="CRC, transmit errors and discards on that IOM host port, last hour">Errors 1h</th>
            <th title="The chassis' links from this IOM to the FI server ports">Chassis links to FI</th>
            <th className="n" title="The busiest of those links, 15 minutes">Busiest</th>
            <th className="n" title="Errors on those links at both ends (IOM fabric port, FI server port), last hour">Errors 1h</th>
          </tr></thead>
          <tbody>
            {links.map((l: BladeLink) => {
              const vic = l.VHBAErrors == null && l.VHBADropped == null ? undefined : (l.VHBAErrors ?? 0) + (l.VHBADropped ?? 0);
              const bad = (vic ?? 0) >= 10 || (l.HostPortErrors ?? 0) >= 10 || (l.LinkErrors ?? 0) >= 10 || l.HostPortUp === false || (l.Links > 0 && l.LinksUp === 0);
              return (
                <tr key={l.WWPN} className={bad ? "hot" : undefined}>
                  <td><span className="mono">{l.WWPN}</span><span className="sub"><Link to={fiLink(l.Domain, l.Side)}>{l.Domain} FI-{l.Side}</Link>{l.Server && <> · <span className="mono" style={{ whiteSpace: "nowrap" }}>{l.Server}</span></>}</span></td>
                  <Errs v={vic} title={`VIC errors ${num(Math.round(l.VHBAErrors ?? 0))}, drops ${num(Math.round(l.VHBADropped ?? 0))}`} />
                  <td className="n">{l.VHBARxBps == null ? <span className="muted">–</span> : `${mbps(l.VHBARxBps)} / ${mbps(l.VHBATxBps)}`}</td>
                  <td style={{ whiteSpace: "nowrap" }}>{l.HostPort ? <>{l.Server?.startsWith(`${l.Chassis}/`) ? "" : `${l.Chassis} `}IOM {l.IOM} port {l.HostPort}{l.HostPortUp === false && <b className="crit"> down</b>}</> : <span className="muted">not reported</span>}</td>
                  <Errs v={l.HostPortErrors} title="IOM host port errors" />
                  <td>{l.Links ? <span className={l.LinksUp < l.Links ? (l.LinksUp ? "warn" : "crit") : undefined}>{l.LinksUp} of {l.Links} up</span> : <span className="muted">not reported</span>}</td>
                  <td className="n"><span className={(l.LinkUtil ?? 0) >= 0.9 ? "crit" : (l.LinkUtil ?? 0) >= 0.7 ? "warn" : undefined}>{pctText(l.LinkUtil)}</span></td>
                  <Errs v={l.LinkErrors} title="IOM fabric port and FI server port errors" />
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {!stats && <p className="note pb">The UCS source keeps no counters (UCS Central 2.0 and later): only the states are shown. A UCS Manager source per domain gives the VIC, IOM and server-port counters.</p>}
    </section>
  );
}
