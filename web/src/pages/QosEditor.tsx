// The tier editor (the qos script's dot plot): every VM in scope as one dot
// by its need on a log scale, spread up and down by how many VMs need about
// the same, with the tier limits as lines you can drag. Dragging recolours the
// dots at once; letting go asks the server for the plan with those limits.
// Canvas for the dots (36k VMs), SVG for the lines.
import { useEffect, useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { num } from "../format";

export type Points = {
  Limits: number[]; Fill: number; Manual: boolean; VCs: string[]; Clusters: string[];
  Name: string[]; VC: number[]; Cluster: number[]; Need: number[]; Max: number[]; Typical: number[]; Flags: number[];
  Over?: number[]; // busiest one-off day since a level change (no routine runs): "went over" as the tier cards count it
};

// Tier colours: calm, told apart by hue; idle grey; a ring marks a VM that
// went over its tier limit on a one-off day (critical, as a marker only).
const TCOL = ["#4b3a9c", "#2f7f8f", "#c47a1c", "#6b8e23", "#a8507a", "#3b6fb6"];
const IDLE = "#b9b1a6";
const CRIT = "#cf3f1c";
const BIG = "#1e1b2e"; // too big for the top tier: ink, not red (calm rule: red marks, never fills)
const NICE = [1, 1.5, 2, 2.5, 3, 4, 5, 6, 7.5, 8, 10];
const H = 300, PT = 34, PB = 26, PL = 10, PR = 10;

const niceNear = (v: number) => {
  const e = 10 ** Math.floor(Math.log10(Math.max(v, 1)));
  let best = e, d = Infinity;
  for (const m of NICE) if (Math.abs(m * e - v) < d) { d = Math.abs(m * e - v); best = m * e; }
  return Math.round(best);
};
const niceStep = (v: number, dir: number) => {
  const all: number[] = [];
  for (let e = 0; e <= 7; e++) for (const m of NICE.slice(0, -1)) all.push(m * 10 ** e);
  const i = all.findIndex((x) => x >= v - 1e-9);
  return Math.round(all[Math.max(0, Math.min(all.length - 1, (all[i] === v ? i : dir > 0 ? i - 1 : i) + dir))]);
};
// niceUp: the smallest round number (NICE x 10^k) at or above v.
const niceUp = (v: number) => {
  for (let e = 0; e <= 8; e++) for (const m of NICE) if (m * 10 ** e >= v - 1e-9) return Math.round(m * 10 ** e);
  return Math.round(v);
};
const hash = (s: string) => {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
  return (h >>> 0) / 4294967296;
};

/** tierOf: the lowest tier whose limit x fill covers the need; idle VMs go to tier 1; 0 = above every tier. */
// tierOf is the server's (qos_plan.go): the lowest tier that holds the need at
// fill; above them all, the top tier for proposed limits, none for limits set by hand.
function tierOf(need: number, idle: boolean, lim: number[], fill: number, manual: boolean) {
  if (idle) return 1;
  for (let i = 0; i < lim.length; i++) if (lim[i] * fill >= need - 1e-9) return i + 1;
  return manual ? 0 : lim.length;
}

export function TierEditor({ pts, fill: fillIn, onCommit, onFill, onReset, range, onRange }: {
  pts: Points; fill: number;
  onCommit: (limits: number[]) => void; onFill: (fill: number) => void; onReset: () => void;
  range: [number, number] | null; onRange: (r: [number, number] | null) => void;
}) {
  const nav = useNavigate();
  const wrap = useRef<HTMLDivElement>(null);
  const cv = useRef<HTMLCanvasElement>(null);
  const [W, setW] = useState(900);
  const [lim, setLim] = useState<number[]>(pts.Limits);
  const [undo, setUndo] = useState<number[][]>([]);
  const [drag, setDrag] = useState<number | null>(null);
  const [act, setAct] = useState<number | null>(null);
  const [brush, setBrush] = useState<[number, number] | null>(null);
  const [tip, setTip] = useState<{ x: number; y: number; i: number } | null>(null);
  const [round, setRound] = useState(true);
  // fill: where a tier is full (the dashed lines), dragged here, sent on release.
  const [fill, setFill] = useState(fillIn);
  const [fdrag, setFdrag] = useState<number | null>(null);
  useEffect(() => { setFill(fillIn); }, [fillIn]);
  const moved = useRef(false); // a drag just ended: its click opens nothing
  useEffect(() => { setLim(pts.Limits); }, [pts]);
  useEffect(() => {
    const el = wrap.current;
    if (!el) return;
    const ro = new ResizeObserver(() => setW(Math.max(320, el.clientWidth)));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  // X: log scale over the needs and the limits.
  const n = pts.Need.length;
  const [lo, hi] = useMemo(() => {
    let mn = Infinity, mx = 1;
    for (let i = 0; i < n; i++) if (!(pts.Flags[i] & 1) && pts.Need[i] > 0) { mn = Math.min(mn, pts.Need[i]); mx = Math.max(mx, pts.Need[i]); }
    for (const l of pts.Limits) mx = Math.max(mx, l);
    if (!isFinite(mn)) mn = 10;
    return [Math.floor(Math.log10(Math.max(mn, 1))), Math.log10(mx * 1.6)];
  }, [pts, n]);
  const X = (v: number) => PL + ((Math.log10(Math.max(v, 1)) - lo) / (hi - lo)) * (W - PL - PR);
  const Xinv = (x: number) => 10 ** (lo + ((x - PL) / (W - PL - PR)) * (hi - lo));

  // Y: a violin. Dots in the same 3 px column spread around the middle, as
  // wide as that column is full, in a fixed order (by name) so they never jump.
  const ys = useMemo(() => {
    const col = new Map<number, number[]>();
    const xs = new Float32Array(n);
    for (let i = 0; i < n; i++) {
      xs[i] = X(pts.Need[i]);
      const k = Math.round(xs[i] / 3);
      let a = col.get(k);
      if (!a) { a = []; col.set(k, a); }
      a.push(i);
    }
    let mx = 1;
    col.forEach((a) => { mx = Math.max(mx, a.length); });
    const y = new Float32Array(n);
    const mid = PT + (H - PT - PB) / 2, half = (H - PT - PB) / 2 - 5;
    col.forEach((a) => {
      a.sort((p, q) => hash(pts.Name[p]) - hash(pts.Name[q]));
      const amp = half * Math.sqrt(a.length / mx);
      a.forEach((i, r) => { y[i] = mid + (a.length === 1 ? 0 : ((r + 0.5) / a.length - 0.5) * 2 * amp); });
    });
    return { xs, y };
  }, [pts, n, W, lo, hi]); // eslint-disable-line react-hooks/exhaustive-deps

  const manual = pts.Manual || lim.length !== pts.Limits.length || lim.some((l, i) => l !== pts.Limits[i]);
  const tiers = useMemo(() => {
    const t = new Int8Array(n);
    for (let i = 0; i < n; i++) t[i] = tierOf(pts.Need[i], (pts.Flags[i] & 1) === 1, lim, fill, manual);
    return t;
  }, [pts, n, lim, fill, manual]);
  // VMs too big for the top tier (only with limits set by hand) and how to fit them.
  const big = useMemo(() => {
    let k = 0, mx = 0;
    for (let i = 0; i < n; i++) if (tiers[i] === 0) { k++; mx = Math.max(mx, pts.Need[i]); }
    const top = lim.length ? lim[lim.length - 1] : 0;
    return { n: k, max: mx, from: top * fill, top, fit: niceUp(mx / fill) };
  }, [tiers, n, lim, fill, pts]);
  const counts = useMemo(() => {
    const c = new Array(lim.length + 1).fill(0), over = new Array(lim.length + 1).fill(0);
    let idle = 0;
    const ov = pts.Over ?? pts.Max;
    for (let i = 0; i < n; i++) {
      c[tiers[i]]++;
      if (pts.Flags[i] & 1) idle++;
      if (tiers[i] > 0 && ov[i] > lim[tiers[i] - 1]) over[tiers[i]]++;
    }
    return { c, over, idle };
  }, [tiers, n, lim, pts]);

  // Draw the dots.
  useEffect(() => {
    const c = cv.current;
    if (!c) return;
    const dpr = window.devicePixelRatio || 1;
    c.width = W * dpr; c.height = H * dpr;
    const g = c.getContext("2d");
    if (!g) return;
    g.setTransform(dpr, 0, 0, dpr, 0, 0);
    g.clearRect(0, 0, W, H);
    // Light colours always: in dark the canvas gets filter invert(.9) hue-rotate(180deg) (theme.css), which turns
    // these into the dark look. Reading the dark tokens here would invert them twice (light grid, dark labels).
    const line = "#e8ddd0";
    const muted = "#6a6175";
    // tier bands (from limit x fill to the next)
    const edges = [10 ** lo, ...lim.map((l) => l * fill)];
    for (let i = 0; i < lim.length; i++) {
      g.globalAlpha = 0.07;
      g.fillStyle = TCOL[Math.min(i, 5)];
      g.fillRect(X(edges[i]), PT, Math.max(0, X(edges[i + 1]) - X(edges[i])), H - PT - PB);
    }
    g.globalAlpha = 1;
    // Too big for the top tier: a hatched zone right of its dashed line.
    if (manual && lim.length) {
      const x0 = X(lim[lim.length - 1] * fill), x1 = W - PR;
      if (x1 > x0) {
        g.save();
        g.beginPath(); g.rect(x0, PT, x1 - x0, H - PT - PB); g.clip();
        g.globalAlpha = 0.06; g.fillStyle = CRIT; g.fillRect(x0, PT, x1 - x0, H - PT - PB);
        g.globalAlpha = 0.22; g.strokeStyle = CRIT; g.lineWidth = 1;
        for (let x = x0 - (H - PT - PB); x < x1; x += 9) { g.beginPath(); g.moveTo(x, H - PB); g.lineTo(x + (H - PT - PB), PT); g.stroke(); }
        g.restore();
      }
    }
    g.strokeStyle = line; g.fillStyle = muted; g.font = "11px Inter, system-ui, sans-serif"; g.textAlign = "center";
    for (let e = Math.ceil(lo); e <= hi; e++) {
      const x = X(10 ** e);
      g.beginPath(); g.moveTo(x + 0.5, PT); g.lineTo(x + 0.5, H - PB); g.stroke();
      g.fillText(num(10 ** e), x, H - 8);
    }
    if (range) {
      g.globalAlpha = 0.14; g.fillStyle = "#c47a1c";
      g.fillRect(X(range[0]), PT, X(range[1]) - X(range[0]), H - PT - PB);
      g.globalAlpha = 1;
    }
    const r = n > 15000 ? 1.6 : n > 4000 ? 2.2 : 3;
    const ov = pts.Over ?? pts.Max;
    for (let i = 0; i < n; i++) {
      const t = tiers[i], idle = (pts.Flags[i] & 1) === 1;
      const inR = !range || (pts.Need[i] >= range[0] && pts.Need[i] <= range[1]);
      g.globalAlpha = inR ? 0.85 : 0.15;
      g.fillStyle = idle ? IDLE : t ? TCOL[Math.min(t - 1, 5)] : BIG;
      g.beginPath(); g.arc(ys.xs[i], ys.y[i], r, 0, 6.2832); g.fill();
      if (inR && (t > 0 ? ov[i] > lim[t - 1] : !idle)) {
        g.globalAlpha = 0.55; g.strokeStyle = CRIT; g.lineWidth = 0.8;
        g.beginPath(); g.arc(ys.xs[i], ys.y[i], r + 1.4, 0, 6.2832); g.stroke();
      }
    }
    g.globalAlpha = 1;
    if (tip) {
      const i = tip.i;
      g.strokeStyle = BIG; g.lineWidth = 2;
      g.beginPath(); g.arc(ys.xs[i], ys.y[i], 6, 0, 6.2832); g.stroke();
    }
  }, [W, ys, tiers, lim, fill, range, tip, lo, hi, n, pts, manual]); // eslint-disable-line react-hooks/exhaustive-deps

  // Nearest dot: a grid of 8 px cells.
  const grid = useMemo(() => {
    const m = new Map<number, number[]>();
    for (let i = 0; i < n; i++) {
      const k = Math.floor(ys.xs[i] / 8) * 1000 + Math.floor(ys.y[i] / 8);
      let a = m.get(k);
      if (!a) { a = []; m.set(k, a); }
      a.push(i);
    }
    return m;
  }, [ys, n]);
  const nearest = (x: number, y: number) => {
    let best = -1, d = 49;
    const cx = Math.floor(x / 8), cy = Math.floor(y / 8);
    for (let a = cx - 1; a <= cx + 1; a++) for (let b = cy - 1; b <= cy + 1; b++) {
      for (const i of grid.get(a * 1000 + b) ?? []) {
        const dd = (ys.xs[i] - x) ** 2 + (ys.y[i] - y) ** 2;
        if (dd < d) { d = dd; best = i; }
      }
    }
    return best;
  };

  const pos = (e: React.PointerEvent) => {
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
    return { x: e.clientX - r.left, y: e.clientY - r.top };
  };
  const commit = (l: number[]) => { setUndo((u) => [...u.slice(-20), lim]); setLim(l); onCommit(l); };
  const down = (e: React.PointerEvent) => {
    const h = (e.target as Element).closest("[data-h]");
    const fh = (e.target as Element).closest("[data-f]");
    const { x, y } = pos(e);
    if (fh && !h) {
      setFdrag(Number(fh.getAttribute("data-f")));
    } else if (h) {
      const i = Number(h.getAttribute("data-h"));
      setUndo((u) => [...u.slice(-20), lim]);
      setDrag(i); setAct(i);
    } else if (nearest(x, y) < 0) {
      setBrush([x, x]);
    } else return;
    (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
    e.preventDefault();
  };
  const move = (e: React.PointerEvent) => {
    const { x, y } = pos(e);
    if (fdrag !== null) {
      const f = Math.min(1, Math.max(0.5, Math.round((20 * Xinv(x)) / lim[fdrag]) / 20));
      if (f !== fill) setFill(f);
      return;
    }
    if (drag !== null) {
      let v = Xinv(x);
      v = round ? niceNear(v) : Math.round(v);
      const mn = drag > 0 ? lim[drag - 1] * 1.02 : 1, mx = drag < lim.length - 1 ? lim[drag + 1] / 1.02 : 1e9;
      if (v < mn || v > mx) return;
      if (v !== lim[drag]) setLim(lim.map((l, i) => (i === drag ? v : l)));
      return;
    }
    if (brush) { setBrush([brush[0], x]); return; }
    const i = nearest(x, y);
    setTip(i >= 0 ? { x, y, i } : null);
  };
  const up = () => {
    if (drag !== null || brush || fdrag !== null) moved.current = true;
    if (fdrag !== null) { setFdrag(null); if (fill !== fillIn) onFill(fill); }
    if (drag !== null) { setDrag(null); onCommit(lim); }
    if (brush) {
      const a = Math.min(...brush), b = Math.max(...brush);
      setBrush(null);
      if (b - a > 6) onRange([Math.round(Xinv(a)), Math.round(Xinv(b))]);
      else setAct(null);
    }
  };
  const click = (e: React.MouseEvent) => {
    if (moved.current) { moved.current = false; return; }
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
    const i = nearest(e.clientX - r.left, e.clientY - r.top);
    if (i >= 0) nav(`/vms/${encodeURIComponent(pts.VCs[pts.VC[i]])}/${encodeURIComponent(pts.Name[i])}`);
  };
  const key = (e: React.KeyboardEvent) => {
    if (act === null || (e.key !== "ArrowLeft" && e.key !== "ArrowRight")) return;
    const v = niceStep(lim[act], e.key === "ArrowRight" ? 1 : -1);
    const mn = act > 0 ? lim[act - 1] : 0, mx = act < lim.length - 1 ? lim[act + 1] : 1e12;
    if (v > mn && v < mx) commit(lim.map((l, i) => (i === act ? v : l)));
    e.preventDefault();
  };

  const t = tip ? tip.i : -1;
  const tt = t >= 0 ? tiers[t] : 0;
  const tl = tt > 0 ? lim[tt - 1] : 0;
  return (
    <div className="qs-ed">
      <div className="qs-ed-bar">
        <span className="note">Each dot is a VM, placed by its need (log scale). <b>Solid line</b>: a tier's IOPS limit. <b>Dashed line</b>: {Math.round(fill * 100)}% of it, where the tier is full: a VM goes in the lowest tier whose dashed line is to its right. Drag a solid line to move a limit, drag a dashed line (its % tag) to change where tiers are full, drag across empty space to pick a range, click a dot to open the VM.</span>
        <span className="qs-ed-act">
          <span className="seg sm" role="group" aria-label="Tiers">
            <button type="button" disabled={lim.length <= 1} onClick={() => commit(lim.slice(0, -1))} aria-label="Remove the top tier">−</button>
            <button type="button" disabled aria-label="Tiers">{lim.length} tier{lim.length === 1 ? "" : "s"}</button>
            <button type="button" disabled={lim.length >= 6} onClick={() => commit([...lim, niceNear(lim[lim.length - 1] * 2.5)])} aria-label="Add a tier on top">+</button>
          </span>
          <label className="qs-chk"><input type="checkbox" checked={round} onChange={(e) => setRound(e.target.checked)} /> Round numbers</label>
          <button type="button" className="btn xs" disabled={!undo.length} onClick={() => { const l = undo[undo.length - 1]; setUndo(undo.slice(0, -1)); setLim(l); onCommit(l); }}>Undo</button>
          {pts.Manual && <button type="button" className="btn xs" onClick={() => { setUndo((u) => [...u, lim]); onReset(); }}>Proposed tiers</button>}
        </span>
      </div>
      {big.n > 0 && (
        <div className="qs-big" role="status">
          <span><b>{num(big.n)} VMs are too big for tier {lim.length}</b>: they need more than {num(Math.round(big.from))} IOPS ({Math.round(fill * 100)}% of its {num(big.top)} limit), up to {num(Math.round(big.max))}. Marked with a red ring in the hatched zone.</span>
          <span className="qs-big-act">
            <button type="button" className="btn xs" onClick={() => commit(lim.map((l, i) => (i === lim.length - 1 ? Math.max(l, big.fit) : l)))}>Raise tier {lim.length} to {num(big.fit)}</button>
            {lim.length < 6 && <button type="button" className="btn xs" onClick={() => commit([...lim, big.fit])}>Add tier {lim.length + 1} at {num(big.fit)}</button>}
            <button type="button" className="more" onClick={() => onRange([Math.ceil(big.from), Math.ceil(big.max)])}>List them</button>
          </span>
        </div>
      )}
      <div ref={wrap} className="qs-plot" tabIndex={0} onKeyDown={key} onPointerDown={down} onPointerMove={move} onPointerUp={up} onPointerCancel={up}
        onPointerLeave={() => setTip(null)} onClick={click} role="img" aria-label={`${num(n)} VMs by need, with ${lim.length} tier limits`}>
        <canvas ref={cv} style={{ width: W, height: H }} />
        <svg width={W} height={H} className="qs-ov">
          {big.n > 0 && (X(big.from) < W - 170
            ? <text x={X(big.from) + 8} y={PT + 14} className="qs-big-lab">Too big for tier {lim.length} →</text>
            : <text x={W - PR - 6} y={PT + 14} textAnchor="end" className="qs-big-lab">Too big for tier {lim.length}</text>)}
          {lim.map((l, i) => {
            const x = X(l * fill), c = TCOL[Math.min(i, 5)];
            return (
              <g key={`f${i}`} data-f={i} className={`qs-f${fdrag === i ? " on" : ""}`}>
                <rect x={x - 6} y={PT} width={12} height={H - PB - PT} fill="transparent" />
                <line x1={x} x2={x} y1={PT} y2={H - PB} stroke={c} strokeWidth={fdrag === i ? 2 : 1.2} strokeDasharray="3 3" />
                <rect x={x - 17} y={H - PB - 18} width={34} height={16} rx={8} fill="#fff" stroke={c} />
                <text x={x} y={H - PB - 6.5} textAnchor="middle" fill={c}>{Math.round(fill * 100)}%</text>
              </g>
            );
          })}
          {lim.map((l, i) => {
            const x = X(l), c = TCOL[Math.min(i, 5)], top = 2;
            return (
              <g key={i} data-h={i} className={`qs-h${act === i ? " on" : ""}`}>
                <rect x={x - 9} y={top} width={18} height={H - PB - top} fill="transparent" />
                <line x1={x} x2={x} y1={top + 20} y2={H - PB} stroke={c} strokeWidth={2.5} />
                <rect x={x - 38} y={top} width={76} height={20} rx={10} fill={c} />
                <text x={x} y={top + 14} textAnchor="middle">T{i + 1} {num(l)}</text>
              </g>
            );
          })}
          {brush && <rect x={Math.min(...brush)} y={PT} width={Math.abs(brush[1] - brush[0])} height={H - PT - PB} fill="#c47a1c" opacity={0.2} />}
        </svg>
        {t >= 0 && tip && (
          <div className="qs-tip" style={{ left: Math.min(tip.x + 14, W - 250), top: Math.max(4, tip.y - 70) }}>
            <b>{pts.Name[t]}</b> <span className="note">{pts.VCs[pts.VC[t]]}{pts.Cluster[t] >= 0 ? ` · ${pts.Clusters[pts.Cluster[t]].split("/").slice(1).join("/")}` : ""}</span><br />
            Needs {num(pts.Need[t])} IOPS · {tt ? `tier ${tt} (${num(tl)})` : `more than the top tier allows (${num(lim[lim.length - 1] * fill)}, ${Math.round(fill * 100)}% of ${num(lim[lim.length - 1])})`}<br />
            Usual day high {num(pts.Typical[t])} · busiest {num(pts.Max[t])}{tl ? ` · ${Math.round((100 * pts.Need[t]) / tl)}% of the limit` : ""}
          </div>
        )}
      </div>
      <div className="qs-legend">
        {lim.map((_l, i) => (
          <span key={i}><i style={{ background: TCOL[Math.min(i, 5)] }} />Tier {i + 1}: {num(counts.c[i + 1])} VMs{counts.over[i + 1] ? `, ${num(counts.over[i + 1])} went over` : ""}</span>
        ))}
        {counts.c[0] > 0 && <span><i className="big" />Too big for tier {lim.length}: {num(counts.c[0])}</span>}
        {counts.idle > 0 && <span><i style={{ background: IDLE }} />Almost idle: {num(counts.idle)}</span>}
        <span><i className="ring" />Went over its limit on some day (routine jobs aside)</span>
        <span>Dashed line: {Math.round(fill * 100)}% of the limit, where a tier is full (drag it, or Full at above)</span>
        {range && <button type="button" className="more" onClick={() => onRange(null)}>Clear the range {num(range[0])}–{num(range[1])}</button>}
      </div>
    </div>
  );
}

/** When the unusual peaks happen: one cell per day and hour (the script's heat map). */
export function PeakHeat({ days, heat }: { days: string[]; heat: number[][] }) {
  const mx = Math.max(1, ...heat.flat());
  const total = heat.flat().reduce((a, b) => a + b, 0);
  if (!total) return <p className="note">No unusual peak in the window.</p>;
  return (
    <div className="qs-heat">
      <div className="qs-heat-g" style={{ gridTemplateColumns: `86px repeat(24, 1fr)` }}>
        <span />
        {Array.from({ length: 24 }, (_, h) => <span key={h} className="qs-hh">{h % 3 === 0 ? String(h).padStart(2, "0") : ""}</span>)}
        {days.map((d, i) => (
          <Row key={d} d={d} row={heat[i]} mx={mx} />
        ))}
      </div>
      <p className="note">Each cell is an hour (your time). Stronger colour = more VMs with an unusual peak then. {num(total)} peaks in {days.length} days.</p>
    </div>
  );
}

function Row({ d, row, mx }: { d: string; row: number[]; mx: number }) {
  const dt = new Date(d + "T00:00:00Z");
  const label = dt.toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short", timeZone: "UTC" });
  return (
    <>
      <span className="qs-hd">{label}</span>
      {row.map((n, h) => (
        <span key={h} className="qs-hc" style={{ opacity: n ? 0.15 + (0.85 * n) / mx : 1 }} data-n={n ? 1 : 0} title={`${label} ${String(h).padStart(2, "0")}:00: ${num(n)} VM${n === 1 ? "" : "s"} with an unusual peak`} />
      ))}
    </>
  );
}
