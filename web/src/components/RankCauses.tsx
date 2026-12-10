// Likely causes from the graph walk (GET /api/rootcause/walk, docs/graph-rca.md): a second opinion next to
// "What the slow VMs share". On the slow VM list and on an incident's page. Numbers and verdicts come from the API.
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, fmtTime, num, qs, type WalkCause, type WalkResp } from "../api";
import { LoadingRows } from "./Status";
import "./analysis.css";

const agreeText: Record<string, string> = {
  agree: "BubbleUp agrees",
  near: "BubbleUp points at an element on the same path",
  differ: "BubbleUp points elsewhere: check both",
};

function evidence(c: WalkCause): string {
  const p: string[] = [];
  if (c.Measured && c.Now != null) p.push(`${c.Metric ?? ""} ${c.Now}${c.Normal != null ? ` (normal ${c.Normal})` : ""}`.trim());
  if (c.Corr != null) p.push(`moves with the latency ${c.Corr.toFixed(2)}`);
  if (!c.Measured) p.push("no metric of its own");
  return p.join(" · ");
}

/** Top causes from the walk. incident: walk that incident's VMs over its span; else the slow VMs now. */
export function RankCauses({ incident, site }: { incident?: string; site?: string }) {
  const q = useQuery({
    queryKey: ["rank-causes", incident ?? "", site ?? ""],
    queryFn: ({ signal }) => api<WalkResp>(`/api/rootcause/walk${qs({ incident, site })}`, signal),
    retry: false, refetchInterval: 60_000,
  });
  const d = q.data;
  if (!d) return q.isPending ? <section className="pn" aria-label="Likely causes"><LoadingRows what="likely causes" rows={2} /></section> : null;
  if (d.SlowVMs < 1 || d.Causes.length === 0) return null;
  const top = d.Causes[0].Score || 1;
  return (
    <section className="pn" aria-labelledby="h-walk">
      <div className="ph">
        <h2 id="h-walk">Likely causes (graph walk)</h2>
        <span className="note">from {num(d.SlowVMs)} slow VM{d.SlowVMs === 1 ? "" : "s"}{d.Capped ? " (the slowest)" : ""} over {d.Window}, read at {fmtTime(d.Focus)}</span>
      </div>
      <p className="an-verdict">{d.Verdict}</p>
      <ul className="an-rows">
        {d.Causes.map((c) => (
          <li key={c.Element}>
            <span className="an-bars" aria-hidden="true"><i style={{ width: `${Math.max(2, (100 * c.Score) / top)}%` }} /><i className="all" style={{ width: `${Math.max(1, c.SlowPct)}%` }} /></span>
            <span>
              <span className="note">{c.Label}</span> {c.Link ? <Link to={c.Link}><b>{c.Name}</b></Link> : <b>{c.Name}</b>}
              <br /><span className="note">{num(c.SlowVMs)} slow VMs behind it ({Math.round(c.SlowPct)}%){c.OfItPct ? `, ${Math.round(c.OfItPct)}% of its VMs slow` : ""} · {evidence(c)}</span>
            </span>
            <span className="an-r" title="Share of the walk that ends here"><b>{Math.round(100 * c.Score)}%</b></span>
          </li>
        ))}
      </ul>
      <div className="an-foot note">
        Red: the walk's score, against the first. Grey: share of slow VMs behind it.
        {d.Bubble && d.Agreement && <> {agreeText[d.Agreement]} ({d.Bubble.Label} {d.Bubble.Name}).</>} A ranking, not proof: open the element to confirm.
      </div>
    </section>
  );
}
