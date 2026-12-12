// NOC wall screen (/wall): big tiles for open problems, slow VMs, late sources, fabric problems and capacity
// runway, and one large panel that steps through them every N seconds. No menu, dark unless ?theme=light,
// updates itself (the same queries and cache keys as Home and the header). Made to be read from 3 m on a
// 1920x1080 TV (docs/themes.md). URL: /wall?cycle=30&panels=problems,slow,sources,fabric,capacity
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, issueText, ms, num, slowCount, srcName, type Capacity } from "../api";
import type { FabricHealth } from "./FabricPage";
import { useOpenProblems } from "../components/openProblems";
import { has, usePresent } from "../components/present";
import { causeName } from "../components/Causes";
import { srcState } from "../srcstate";
import { fmtTime } from "../format";
import { forceTheme } from "../theme";
import { countTone, panelAt, runwayText, runwayTone, soonestPools, wallParams, type Tone, type WallPanel } from "../wall";
import "./wall.css";

const titles: Record<WallPanel, string> = {
  problems: "Open problems",
  slow: "Slowest VMs",
  sources: "Sources",
  fabric: "Fabric",
  capacity: "Capacity runway",
};
const ROWS = 5;
const fabricKeys = ["hba_not_logged_in", "hba_not_zoned", "zone_member_offline", "single_fabric"] as const;

type Row = { key: string; what: ReactNode; where?: ReactNode; fig?: ReactNode; tone: Tone };

export function WallPage() {
  const { search } = useLocation();
  const p = useMemo(() => wallParams(search), [search]);
  useEffect(() => {
    forceTheme(p.theme);
    document.body.classList.add("wall-body");
    return () => { forceTheme(null); document.body.classList.remove("wall-body"); };
  }, [p.theme]);

  const present = usePresent();
  const op = useOpenProblems(present);
  const { sum, est, src, parts } = op;
  const mds = has(present, ["MDS"]) && !!present?.MDS;
  const fh = useQuery({ queryKey: ["fabrichealth", "counts"], queryFn: ({ signal }) => api<FabricHealth>("/api/fabric/health?maps=0", signal), refetchInterval: 60_000, retry: false, enabled: mds });
  const cap = useQuery({ queryKey: ["capacity", "90d"], queryFn: ({ signal }) => api<Capacity>("/api/capacity?window=90d", signal), refetchInterval: 300_000, retry: false });

  // One clock for the time shown and the panel cycle; a tile click starts the cycle again from that panel.
  const [now, setNow] = useState(() => Date.now());
  const [from, setFrom] = useState(() => ({ at: Date.now(), idx: 0 }));
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  const idx = (from.idx + panelAt(p.panels, p.cycle, (now - from.at) / 1000)) % p.panels.length;
  const shown = p.panels[idx];
  const pick = (k: WallPanel) => { const i = p.panels.indexOf(k); if (i >= 0) setFrom({ at: Date.now(), idx: i }); };
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.key === "ArrowRight") setFrom({ at: Date.now(), idx: (idx + 1) % p.panels.length });
      if (e.key === "ArrowLeft") setFrom({ at: Date.now(), idx: (idx + p.panels.length - 1) % p.panels.length });
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [idx, p.panels.length]);

  const iss = sum.data?.Summary?.Issues ?? {};
  const e = est.data;
  const fhd = fh.data;
  const portN = fhd ? (fhd.ProblemCounts ? Object.entries(fhd.ProblemCounts).reduce((n, [st, k]) => (st === "ok" || st === "unused" ? n : n + k), 0) : fhd.ProblemsTotal ?? 0) : 0;
  const drainN = fhd?.ProblemCounts?.drain ?? 0;
  const fabricN = fabricKeys.reduce((n, k) => n + (iss[k] ?? 0), 0) + portN;
  const lateSrc = (src.data?.Sources ?? []).filter((s) => s.Status === "late" || s.Status === "failing");
  const pools = soonestPools(cap.data?.Pools, ROWS);
  const first = pools[0];
  const firstFull = first && first.Total > 0 && first.Used / first.Total >= 0.95;
  const unknownOpen = sum.isError || (!parts.total && (est.isError || est.isPending));

  const tiles: { k: WallPanel; n: string; label: string; tone: Tone }[] = [
    { k: "problems", n: unknownOpen && !parts.total ? "?" : num(parts.total), label: "open problems", tone: unknownOpen && !parts.total ? "none" : countTone(parts.total) },
    { k: "slow", n: e ? slowCount(e) : "?", label: "VMs slow", tone: e && !e.VMsUnknown ? countTone(e.SlowTotal) : "none" },
    { k: "sources", n: src.data ? num(lateSrc.length) : "?", label: lateSrc.length === 1 ? "source late" : "sources late", tone: src.data ? countTone(lateSrc.length, lateSrc.some((s) => s.Status === "failing") ? "crit" : "warn") : "none" },
    { k: "fabric", n: sum.data ? num(fabricN) : "?", label: "fabric problems", tone: sum.data ? countTone(fabricN, drainN || iss.hba_not_logged_in ? "crit" : "warn") : "none" },
    { k: "capacity", n: firstFull ? "full" : first ? runwayText(first.DaysLeft) : "–", label: first ? `runway, ${first.Name}` : "capacity runway", tone: firstFull ? "crit" : first ? runwayTone(first.DaysLeft) : "none" },
  ];

  const rows: Record<WallPanel, () => Row[]> = {
    problems: () => [
      ...parts.causes.map((c) => { const [what, where] = causeName(c); return { key: `c-${c.Key}`, what, where, fig: c.Now != null ? ms(c.Now) : undefined, tone: "crit" as Tone }; }),
      ...parts.crit.map((x) => ({ key: `p-${x.Rule}`, what: x.Title, where: x.Category, fig: x.Count > 1 ? num(x.Count) : undefined, tone: "crit" as Tone })),
      ...parts.issues.map((k) => ({ key: `i-${k}`, what: issueText[k] ?? k, fig: num(iss[k] ?? 0), tone: "warn" as Tone })),
      ...parts.sources.map((s) => ({ key: `s-${s.Name}`, what: `${srcName(s.Name)} ${srcState(s)}`, where: s.Type, tone: (s.Status === "failing" ? "crit" : "warn") as Tone })),
      ...parts.expiries.map((x, i) => ({ key: `x-${i}`, what: `${x.Kind} ${x.Name} ends`, where: x.Source, fig: x.DaysLeft <= 0 ? "ended" : `${num(x.DaysLeft)} d`, tone: (x.Level === "crit" ? "crit" : "warn") as Tone })),
      ...parts.incidents.map((x) => ({ key: `n-${x.ID}`, what: x.Title, tone: "warn" as Tone })),
      ...(parts.unlisted ? [{ key: "more", what: `${num(parts.unlisted)} more slow spots in storage`, tone: "warn" as Tone }] : []),
    ],
    slow: () => (e?.Slow ?? []).map((v) => ({ key: `${v.VC}/${v.Name}`, what: v.Name, where: v.Host ? `${v.Host} · ${v.VC}` : v.VC, fig: ms(v.Now), tone: "crit" as Tone })),
    sources: () => [...(src.data?.Sources ?? [])]
      .sort((a, b) => rank(a.Status) - rank(b.Status) || a.Name.localeCompare(b.Name))
      .map((s) => ({ key: s.Name, what: srcName(s.Name), where: s.Type, fig: srcState(s), tone: (s.Status === "failing" ? "crit" : s.Status === "late" || s.Status === "partial" ? "warn" : "ok") as Tone })),
    fabric: () => [
      ...(mds ? [{ key: "ports", what: drainN ? `Switch ports to look at, ${num(drainN)} slow drain` : "Switch ports to look at", fig: fhd ? num(portN) : "?", tone: fhd ? countTone(portN, drainN ? "crit" : "warn") : "none" as Tone }] : []),
      ...fabricKeys.map((k) => ({ key: k, what: k === "zone_member_offline" ? "Zones with an offline member" : k === "single_fabric" ? "VMs on one fabric only" : issueText[k] ?? k, fig: num(iss[k] ?? 0), tone: countTone(iss[k] ?? 0, k === "hba_not_logged_in" ? "crit" : "warn") })),
    ],
    capacity: () => pools.map((x) => {
      const full = x.Total > 0 && x.Used / x.Total >= 0.95;
      return { key: `${x.Array}/${x.Name}`, what: x.Name, where: `${arrayLabel(x.Array)} · ${x.Total > 0 ? Math.round((x.Used / x.Total) * 100) : 0}% used${x.Stale ? " · last known" : ""}`, fig: full ? "full" : runwayText(x.DaysLeft), tone: full ? "crit" : runwayTone(x.DaysLeft) };
    }),
  };
  const list = rows[shown]();
  // The estate sends the slowest 200: "more" counts every slow VM.
  const more = Math.max(list.length, shown === "slow" ? e?.SlowTotal ?? 0 : 0) - ROWS;
  const updated = Math.max(sum.dataUpdatedAt, est.dataUpdatedAt, src.dataUpdatedAt);
  const down = sum.isError;

  return (
    <div className="wall" data-panel={shown}>
      <header className="wall-head">
        <span className="wall-brand">SAN<b>set</b></span>
        <span className="wall-clock" aria-label="Time">{fmtTime(now)}</span>
        <span className={`wall-upd${down ? " down" : ""}`} role="status">
          {down ? "API not answering: last known numbers" : updated ? `updated ${fmtTime(updated)}` : "loading…"}
        </span>
      </header>
      <section className="wall-tiles" aria-label="Summary">
        {tiles.filter((t) => p.panels.includes(t.k)).map((t) => (
          <button type="button" key={t.k} className={`wall-tile ${t.tone}`} aria-current={t.k === shown ? "true" : undefined} onClick={() => pick(t.k)}>
            <span className="wall-n">{t.n}</span>
            <span className="wall-l">{t.label}</span>
          </button>
        ))}
      </section>
      <section className="wall-panel" aria-live="polite" aria-label={titles[shown]}>
        <div className="wall-ph">
          <h1>{titles[shown]}</h1>
          {p.panels.length > 1 && (
            <span className="wall-dots" aria-hidden="true">
              {p.panels.map((k, i) => <i key={k} className={i === idx ? "on" : undefined} />)}
            </span>
          )}
        </div>
        {list.length === 0 ? (
          <p className="wall-calm" key={shown}>{calm(shown, !!(shown === "capacity" ? cap.data : shown === "slow" ? e : sum.data))}</p>
        ) : (
          // Keyed on the panel: each turn of the rotation fades its rows in once; a data refresh keeps them still.
          <ol className="wall-rows" key={shown}>
            {list.slice(0, ROWS).map((r) => (
              <li key={r.key} className={r.tone}>
                <span className="wall-what">{r.what}{r.where ? <span className="wall-where">{r.where}</span> : null}</span>
                {r.fig != null && <span className="wall-fig">{r.fig}</span>}
              </li>
            ))}
            {more > 0 && <li className="wall-more">and {num(more)} more</li>}
          </ol>
        )}
      </section>
    </div>
  );
}

const rank = (s: string) => (s === "failing" ? 0 : s === "late" ? 1 : s === "partial" ? 2 : 3);

function calm(k: WallPanel, known: boolean): string {
  if (!known) return "Not known yet";
  switch (k) {
    case "problems": return "No open problems";
    case "slow": return "No slow VMs";
    case "sources": return "No sources configured";
    case "fabric": return "No fabric problems";
    case "capacity": return "No pool is filling up";
  }
}
