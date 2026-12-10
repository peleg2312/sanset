import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { ErrLine } from "../components/Status";
import { api, bytes, num, qs, type NetAppSizing as Sizing, type NetAppVol } from "../api";
import { useUrlState } from "../components/urlState";
import { FilterInput } from "../components/FilterInput";
import { ArrayLink } from "../components/ArrayLink";

const PAGE = 10;

function Verdict({ v }: { v: NetAppVol }) {
  if (v.Dir === "shrink") return <span className="tag ok">Give back {bytes(v.Change)}</span>;
  if (v.Autosize) return <span className="tag info" title={`Autosize ${v.AutosizeMode}, up to ${bytes(v.AutosizeMax)}`}>Autosize covers it</span>;
  return <span className="tag warn">Grow by {bytes(v.Change)}</span>;
}

/**
 * NetApp volumes that hold LUNs, sized against their LUNs + snapshot reserve
 * (+ snapshots that spill past it, + fractional reserve). From Harvest; docs/capacity.md.
 */
export function NetAppSizing() {
  const [{ na, nao, naq }, set] = useUrlState({ na: "grow", nao: 0, naq: "" });
  const q = useQuery({
    queryKey: ["reclaim-netapp", na, nao, naq],
    queryFn: ({ signal }) => api<Sizing>(`/api/reclaim/netapp${qs({ dir: na, q: naq, offset: nao, limit: PAGE })}`, signal),
    placeholderData: keepPreviousData,
    retry: false,
  });
  const d = q.data;
  return (
    <section className="pn" id="netapp">
      <div className="ph">
        <h2>NetApp volume sizes<span className="count">{d ? `${num(d.Checked)} volumes with LUNs, ${num(d.Fine)} sized right${d.Shrink.Bytes ? `, ${bytes(d.Shrink.Bytes)} to give back` : ""}${d.Unsure ? `, ${num(d.Unsure)} may be too big (snapshot data missing, check first)` : ""}` : ""}</span></h2>
        <div className="tools">
          <FilterInput className="inp sm" style={{ width: 220 }} type="search" placeholder="Volume, SVM or cluster" value={naq} onCommit={(v) => set({ naq: v, nao: 0 })} aria-label="Find a volume" />
          <div className="seg sm" role="group" aria-label="Too small or too big">
            <button type="button" aria-pressed={na === "grow"} onClick={() => set({ na: "grow", nao: 0 })}>Too small{d && <small>{num(d.Grow.Count)}</small>}</button>
            <button type="button" aria-pressed={na === "shrink"} onClick={() => set({ na: "shrink", nao: 0 })}>Too big{d && <small>{num(d.Shrink.Count)}</small>}</button>
          </div>
        </div>
      </div>
      {q.isPending ? (
        <div className="pb" aria-busy="true"><span className="skel" style={{ display: "block", height: 150 }} /></div>
      ) : q.isError ? (
        <ErrLine onRetry={() => void q.refetch()}>No NetApp numbers: {(q.error as Error).message}</ErrLine>
      ) : !d || d.Checked === 0 ? (
        <div className="empty">No NetApp volumes with LUNs from Harvest yet.</div>
      ) : d.Rows.length === 0 ? (
        <div className="empty">{na === "grow" ? "No volume is too small for its LUNs." : "No volume is much bigger than its LUNs need."}</div>
      ) : (
        <div className="scroll">
          <table className="st-tbl fixed st-1l" style={{ opacity: q.isPlaceholderData ? 0.5 : 1, transition: "opacity .18s" }}>
            <colgroup><col style={{ width: "22%" }} /><col style={{ width: "11%" }} /><col style={{ width: "9%" }} /><col style={{ width: "9%" }} /><col style={{ width: "15%" }} /><col /></colgroup>
            <thead><tr><th>Volume</th><th className="n">LUNs</th><th className="n">Size</th><th className="n">Right size</th><th>Verdict</th><th>Why</th></tr></thead>
            <tbody>
              {d.Rows.map((v) => (
                <tr key={v.Cluster + v.SVM + v.Volume}>
                  <td title={`${v.Cluster} / ${v.SVM} / ${v.Volume}${v.Aggr ? ` on ${v.Aggr}` : ""}`}><b>{v.Volume}</b><span className="sub"><ArrayLink name={v.Cluster} platform="ontap" tab="capacity" /> · {v.SVM}</span></td>
                  <td className="n" title={`${bytes(v.WrittenBytes)} written`}>{bytes(v.LUNBytes)}<span className="sub">{v.LUNs} LUN{v.LUNs === 1 ? "" : "s"}</span></td>
                  <td className="n">{bytes(v.SizeBytes)}</td>
                  <td className="n" title={v.Detail}>{bytes(v.RightBytes)}</td>
                  <td><Verdict v={v} /></td>
                  <td title={`${v.Why}. ${v.Detail}`} className="note">{v.Why}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {d && d.Total > PAGE && (
        <div className="st-foot">
          <span>{`${num(nao + 1)} to ${num(nao + d.Rows.length)} of ${num(d.Total)}`}</span>
          <span style={{ display: "flex", gap: 6 }}>
            <button type="button" className="btn xs" disabled={nao === 0} onClick={() => set({ nao: Math.max(0, nao - PAGE) })}>Previous</button>
            <button type="button" className="btn xs" disabled={nao + PAGE >= d.Total} onClick={() => set({ nao: nao + PAGE })}>Next</button>
          </span>
        </div>
      )}
      <div className="st-foot"><span>Right size = LUNs + fractional reserve + snapshot space + 10%, keeping the snapshot reserve %.</span></div>
    </section>
  );
}
