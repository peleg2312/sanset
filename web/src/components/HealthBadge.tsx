import "../pages/report.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, healthCats, healthPath, type HealthScore } from "../api";

// A small health score badge for an object's own page; links to its row on the Health page.
export function HealthBadge({ kind, name }: { kind: HealthScore["Kind"]; name: string }) {
  const q = useQuery({
    queryKey: ["healthscore", kind, name],
    queryFn: ({ signal }) => api<HealthScore>(healthPath(kind, name), signal),
    refetchInterval: 120_000,
    retry: false,
  });
  // Hold the badge's place while it loads so the header row does not jump; no badge if the score is unknown.
  if (q.isPending) return <span className="hs-badge hs-sk" aria-hidden="true" />;
  if (!q.data) return null;
  const d = q.data;
  const ds = d.Deductions ?? [];
  const title = ds.length
    ? `${ds.length} open issue${ds.length > 1 ? "s" : ""}${d.Worst ? `, worst ${healthCats[d.Worst] ?? d.Worst}` : ""}\n` + ds.slice(0, 5).map((x) => `−${x.Points} ${healthCats[x.Category] ?? x.Category}: ${x.Title}`).join("\n") + (ds.length > 5 ? `\n…and ${ds.length - 5} more` : "")
    : "No open issue";
  return (
    <Link
      className={`hs-badge ${d.Color}${d.Uncertain ? " unc" : ""}`}
      to={`/health?kind=${enc(kind)}&q=${enc(name)}&open=${enc(name)}`}
      title={d.Uncertain ? `${title}\n\nUncertain: ${d.Note}` : title}
      aria-label={`Health ${d.Score} of 100, ${d.Color}${d.Uncertain ? ", uncertain" : ""}${ds.length ? `, ${ds.length} open issue${ds.length > 1 ? "s" : ""}` : ""}`}
    >
      <small>Health</small><b>{d.Score}</b><span className="hs-of">/100</span>{d.Uncertain ? <small>?</small> : null}
    </Link>
  );
}
