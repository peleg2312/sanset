import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, healthCats, healthPath, type HealthColor, type HealthScore } from "../api";

// One health style everywhere (styles.css .hs-badge, .hs-pill): the score, then the word, "28 · poor".
export const healthWord: Record<HealthColor, string> = { good: "good", fair: "fair", poor: "poor" };
const uncertainTip = (note?: string) => `? = uncertain: part of the score could not be read${note ? ` (${note})` : ""}, so it may be off.`;

/** A small health pill for lists: "70 · fair", "?" when uncertain (explained on hover). Links to the Health page. */
export function HealthPill({ score, color, uncertain, note, to, title }: { score: number; color: HealthColor; uncertain?: boolean; note?: string; to?: string; title?: string }) {
  const tip = [title, uncertain ? uncertainTip(note) : ""].filter(Boolean).join("\n\n") || undefined;
  const body = <>{score} · {healthWord[color] ?? color}{uncertain ? <span aria-hidden="true">?</span> : null}</>;
  const cls = `hs-pill ${color}${uncertain ? " unc" : ""}`;
  const label = `Health ${score} of 100, ${healthWord[color] ?? color}${uncertain ? ", uncertain" : ""}`;
  return to ? <Link className={cls} to={to} title={tip} aria-label={label}>{body}</Link> : <span className={cls} title={tip} aria-label={label}>{body}</span>;
}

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
      title={`Health score out of 100\n${title}${d.Uncertain ? `\n\n${uncertainTip(d.Note)}` : ""}`}
      aria-label={`Health ${d.Score} of 100, ${healthWord[d.Color] ?? d.Color}${d.Uncertain ? ", uncertain" : ""}${ds.length ? `, ${ds.length} open issue${ds.length > 1 ? "s" : ""}` : ""}`}
    >
      <small>Health</small><b>{d.Score}</b><span className="hs-w">· {healthWord[d.Color] ?? d.Color}</span>{d.Uncertain ? <span className="hs-q" aria-hidden="true">?</span> : null}
    </Link>
  );
}
