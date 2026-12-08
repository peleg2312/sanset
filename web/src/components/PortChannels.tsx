// The switch page's port-channels: each one's member ports, and the member
// that carries more than its share (peer outlier "pc-member", docs/portchannel.md).
import { useQuery } from "@tanstack/react-query";
import { api, type PortChannel } from "../api";
import type { Outliers } from "./Analysis";

export function PortChannels({ sw, list, known, pick, sel }: { sw: string; list: PortChannel[]; known: boolean; pick: (port: string) => void; sel: string }) {
  // Same query as Home's "Odd one out" card: usually cached already.
  const oq = useQuery({ queryKey: ["outliers"], queryFn: ({ signal }) => api<Outliers>("/api/outliers", signal), retry: false, staleTime: 60_000 });
  const uneven = new Map((oq.data?.Outliers ?? []).filter((o) => o.Kind === "pc-member" && o.Group.startsWith(sw + " ")).map((o) => [o.Group.slice(sw.length + 1), o]));
  if (!known) return <p className="note" style={{ margin: 0 }}>Members not read yet: this snapshot came before SANset read show port-channel database.</p>;
  if (list.length === 0) return <p className="note" style={{ margin: 0 }}>No port-channels on this switch, or the switch refused show port-channel database.</p>;
  return (
    <table>
      <thead><tr><th>Port-channel</th><th>State</th><th>Speed</th><th>Members</th><th>Traffic</th></tr></thead>
      <tbody>
        {list.map((pc) => {
          const o = uneven.get(pc.Name);
          const ms = pc.Members ?? [];
          return (
            <tr key={pc.Name} className={o ? "hot" : undefined}>
              <td className="mono"><button type="button" className="linkish mono" onClick={() => pick(pc.Name)} aria-pressed={sel === pc.Name}>{pc.Name}</button></td>
              <td>{pc.State || <span className="muted">unknown</span>}</td>
              <td>{pc.Speed}</td>
              <td>
                <span style={{ display: "inline-flex", flexWrap: "wrap", gap: 6 }}>
                  {ms.map((m) => {
                    const up = ["up", "trunking"].includes(m.State.toLowerCase());
                    return (
                      <button key={m.Port} type="button" className={`tag ${!up ? "crit" : o && o.Member === sw + " " + m.Port ? "warn" : ""}`} onClick={() => pick(m.Port)} aria-pressed={sel === m.Port}
                        title={`${m.Port}: ${m.State || "state unknown"}${m.Speed ? `, ${m.Speed}` : ""}`}>
                        <span className="mono">{m.Port}</span>{!up && ` ${m.State || "?"}`}
                      </button>
                    );
                  })}
                  {ms.length === 0 && <span className="muted">none listed</span>}
                </span>
              </td>
              <td>{o ? <span className="tag warn" title={o.Next}>uneven: {o.Member.slice(sw.length + 1)} at {Math.round(o.Value)}%, others {Math.round(o.PeerMedian)}%</span> : <span className="muted">{oq.data ? "even" : ""}</span>}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}
