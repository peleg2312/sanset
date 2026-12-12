import type { ReactNode } from "react";
import type React from "react";
import { Link } from "react-router-dom";
import { Term } from "./Term";
import "./answer.css";

export type Tone = "ok" | "warn" | "crit" | "pending" | "none";

// Marks drawn as SVG so they stay crisp and centred at any size (font glyphs vary by platform).
const paths: Record<Tone, string> = { ok: "M4.5 8.5l2.4 2.4L11.5 5.6", warn: "M8 4.2v4.6M8 11.3v.4", crit: "M5.2 5.2l5.6 5.6M10.8 5.2l-5.6 5.6", pending: "M4.6 8h.1M8 8h.1M11.4 8h.1", none: "M5 8h6" };
const Mark = ({ t }: { t: Tone }) => <svg viewBox="0 0 16 16" aria-hidden="true" focusable="false"><path d={paths[t]} /></svg>;
const mark: Record<Tone, React.ReactNode> = { ok: <Mark t="ok" />, warn: <Mark t="warn" />, crit: <Mark t="crit" />, pending: <Mark t="pending" />, none: <Mark t="none" /> };
const toneWord: Record<Tone, string> = { ok: "OK", warn: "Look", crit: "Problem", pending: "Checking", none: "No data" };

/** One check a non-expert should not miss: a short label, its state, one plain line, and where to see more. */
export type Check = { k: string; label: string; tone: Tone; text: ReactNode; to?: string; onOpen?: () => void; open?: string };

/**
 * The plain-language answer at the top of an object page: is it OK, and if not what is wrong,
 * who can fix it and what to do now. Below it, every check SANset made in one line each, so nothing
 * important hides in the expert detail further down.
 */
export function Answer({ tone, headline, lines, checks, label = "In plain words" }: {
  tone: Tone; headline: ReactNode; lines?: { label: string; body: ReactNode }[]; checks?: Check[]; label?: string;
}) {
  return (
    <section className={`ans ${tone}`} aria-label={label}>
      <div className="ans-main">
        <span className={`ans-mark ${tone}`} aria-hidden="true">{mark[tone]}</span>
        <div className="ans-text">
          <p className="ans-head" role="status"><span className="sr-only">{toneWord[tone]}: </span>{headline}</p>
          {lines && lines.length > 0 && (
            <dl className="ans-lines">
              {lines.map((l) => <div key={l.label}><dt>{l.label}</dt><dd>{l.body}</dd></div>)}
            </dl>
          )}
        </div>
      </div>
      {checks && checks.length > 0 && (
        <ul className="ans-checks" aria-label="What SANset checked">
          {checks.map((c) => (
            <li key={c.k} className={c.tone}>
              <span className={`amk ${c.tone}`} aria-label={toneWord[c.tone]}>{mark[c.tone]}</span>
              <span className="ck-l">{c.label}</span>
              <span className="ck-t">{c.text}</span>
              {c.to?.startsWith("#") ? <a className="ck-go" href={c.to}>{c.open ?? "Open"}</a>
                : c.to ? <Link className="ck-go" to={c.to}>{c.open ?? "Open"}</Link>
                : c.onOpen ? <button type="button" className="ck-go linkish" onClick={c.onOpen}>{c.open ?? "Details"}</button> : <span />}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

/** One stop on the simple path picture. lanes: the two fabrics, when the stop is the SAN network. */
export type Stop = { key: string; title: string; term?: string; name: string; sub?: string; tone: Tone; to?: string; onOpen?: () => void; lanes?: { label: string; tone: Tone; text: string }[];
  /** Several objects in one stop (a VM on two arrays): each name is its own link, under the stop's name. */
  links?: { label: string; to: string }[] };

/**
 * The storage path as a few plain stops (VM, host, SAN network, array, storage), each with a status mark.
 * The full path, with every HBA, port and LUN, stays in the expert view.
 */
/** A long name ("SG_SHARED_APP and 2 more") may break after "_" or "-", not mid-word ("SG_SHARED_AP" / "P"). */
const breakable = (n: ReactNode) => typeof n !== "string" ? n : n.split(/(?<=[_-])/).flatMap((p, i) => (i ? [<wbr key={i} />, p] : [p]));

export function PathStrip({ stops, label = "The path to its storage, simply" }: { stops: Stop[]; label?: string }) {
  return (
    <ol ref={pauseOffscreen} className="pstrip" aria-label={label}>
      {stops.map((s, i) => {
        const body = (
          <>
            <span className="ps-t">{s.term ? <Term k={s.term}>{s.title}</Term> : s.title}<span className={`amk ${s.tone}`} aria-label={toneWord[s.tone]}>{mark[s.tone]}</span></span>
            <span className="ps-n" title={s.name}>{breakable(s.name)}</span>
            {s.lanes ? (
              <span className="ps-lanes">
                {s.lanes.map((l) => <span key={l.label} className={`ps-lane ${l.tone} ${l.label === "B" ? "lane-b" : "lane-a"}`} title={l.text}>{l.label}<i>{l.text}</i></span>)}
              </span>
            ) : s.links?.length ? <span className="ps-s">{s.links.map((l, i) => <span key={l.to}>{i > 0 && ", "}<Link to={l.to}>{l.label}</Link></span>)}</span>
              : s.sub ? <span className="ps-s">{s.sub}</span> : null}
          </>
        );
        return (
          <li key={s.key} className={`ps ${s.tone}`}>
            {i > 0 && <Link2 from={stops[i - 1]} to={s} i={i} />}
            {s.links?.length ? <div className="ps-box">{body}</div>
              : s.to?.startsWith("#") ? <a className="ps-box" href={s.to}>{body}</a>
              : s.to ? <Link className="ps-box" to={s.to}>{body}</Link>
              : s.onOpen ? <button type="button" className="ps-box" onClick={s.onOpen}>{body}</button>
                : <div className="ps-box">{body}</div>}
          </li>
        );
      })}
    </ol>
  );
}

// The moving dots on healthy links stop while the strip is off screen (no painting nobody sees).
function pauseOffscreen(el: HTMLOListElement | null) {
  if (!el || typeof IntersectionObserver === "undefined") return;
  const io = new IntersectionObserver(([e]) => el.classList.toggle("off", !e.isIntersecting));
  io.observe(el);
  return () => io.disconnect();
}

const quiet = (t: Tone) => t === "ok" || t === "warn" || t === "none";

/**
 * The link between two stops, as a tiny SVG: one line, or the two fabric lanes beside a SAN network stop.
 * It draws in once (stroke-dashoffset). A healthy link carries a slow, faint run of dots (data flowing);
 * a lane that is down is a static dashed line with a small marker, never moving or flashing.
 */
function Link2({ from, to, i }: { from: Stop; to: Stop; i: number }) {
  const lanes = (to.lanes?.length ?? 0) >= 2 ? to.lanes! : (from.lanes?.length ?? 0) >= 2 ? from.lanes! : undefined;
  const delay = { animationDelay: `${Math.min(i, 6) * 40}ms` };
  if (lanes) {
    const ys = lanes.length === 2 ? [8, 20] : lanes.map((_, k) => 5 + (18 * k) / (lanes.length - 1));
    return (
      <svg className="ps-link lanes" viewBox="0 0 32 28" aria-hidden="true" focusable="false">
        {lanes.map((l, k) => {
          const down = l.tone === "crit";
          const fab = l.label === "B" ? "b" : "a";
          // Into the SAN stop the lanes split from one line; out of it they join again.
          const d = to.lanes === lanes ? `M2 14 C11 14 11 ${ys[k]} 20 ${ys[k]} L30 ${ys[k]}` : `M2 ${ys[k]} L12 ${ys[k]} C21 ${ys[k]} 21 14 30 14`;
          return (
            <g key={l.label} className={`lane ${fab}${down ? " down" : ""}`}>
              <path className="ln" pathLength={1} d={d} style={delay} />
              {!down && quiet(from.tone) && quiet(to.tone) && l.tone !== "none" && <path className="fl" d={d} />}
              {down && <circle className="mk" cx={to.lanes === lanes ? 22 : 10} cy={ys[k]} r={2.4} />}
            </g>
          );
        })}
      </svg>
    );
  }
  const flow = quiet(from.tone) && quiet(to.tone) && from.tone !== "none" && to.tone !== "none";
  return (
    <svg className="ps-link" viewBox="0 0 32 28" aria-hidden="true" focusable="false">
      <path className="ln" pathLength={1} d="M2 14 L27 14" style={delay} />
      {flow && <path className="fl" d="M2 14 L27 14" />}
      <path className="hd" d="M25 10 L30 14 L25 18" style={delay} />
    </svg>
  );
}

/** Worst of several tones: crit, then warn, then ok; none and pending only when nothing else is known. */
export function worst(...ts: Tone[]): Tone {
  for (const t of ["crit", "warn", "ok", "pending"] as Tone[]) if (ts.includes(t)) return t;
  return "none";
}
