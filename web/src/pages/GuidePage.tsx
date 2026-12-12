import { useEffect, useMemo, useRef, type MouseEvent } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { FilterInput } from "../components/FilterInput";
import { Purpose } from "../components/Purpose";
import { useUrlState } from "../components/urlState";
import { GUIDE, GUIDE_INTRO, guideFor, type GuideSection } from "../guide/content";
import "./guide.css";

// The SANset guide inside the app (/guide). Text lives in guide/content.ts, which also builds the offline
// guide (docs/guide/index.html). ?for=<app path> opens the section that explains that page (the header's ?
// button); #<id> opens one section; ?q= filters sections by words.

const plain = (html: string) => html.replace(/<[^>]+>/g, " ").replace(/&[a-z]+;/g, " ").replace(/\s+/g, " ").toLowerCase();
const index = GUIDE.flatMap((g) => g.sections.map((s) => ({ g: g.title, s, text: `${s.title} ${plain(s.body)}`.toLowerCase() })));

function matches(text: string, q: string) {
  const words = q.toLowerCase().split(/\s+/).filter(Boolean);
  return words.every((w) => text.includes(w));
}

export function GuidePage() {
  const [{ q, for: from }, set] = useUrlState({ q: "", for: "" });
  const { hash } = useLocation();
  const nav = useNavigate();
  const body = useRef<HTMLDivElement>(null);
  const shown = useMemo(() => new Set(index.filter((x) => !q || matches(x.text, q)).map((x) => x.s.id)), [q]);
  const target = hash ? decodeURIComponent(hash.slice(1)) : from ? guideFor(from) : undefined;

  useEffect(() => {
    if (!target) return;
    const el = document.getElementById(`gd-${target}`);
    if (!el) return;
    el.scrollIntoView({ block: "start" });
    el.classList.add("gd-hit");
    const t = setTimeout(() => el.classList.remove("gd-hit"), 1600);
    return () => clearTimeout(t);
  }, [target]);

  // Links inside the guide text are plain <a href="/path">: open app pages without reloading.
  const onClick = (e: MouseEvent<HTMLDivElement>) => {
    const a = (e.target as HTMLElement).closest("a");
    const href = a?.getAttribute("href");
    if (!a || !href || e.metaKey || e.ctrlKey || e.shiftKey || a.target) return;
    if (href.startsWith("#")) {
      e.preventDefault();
      nav({ search: "", hash: href }, { replace: false });
    } else if (href.startsWith("/") && !href.startsWith("/api/")) {
      e.preventDefault();
      nav(href);
    }
  };

  const fromLabel = from && target ? index.find((x) => x.s.id === target)?.s.title : undefined;
  return (
    <>
      <div className="st-head">
        <div><h1>Guide</h1><Purpose /></div>
        <button type="button" className="btn xs" onClick={() => window.print()}>Print</button>
      </div>
      <div className="ss-bar solo" role="search">
        <FilterInput className="inp search sm" value={q} placeholder="Search the guide" aria-label="Search the guide" onCommit={(v) => set({ q: v })} />
        {q && <button type="button" className="linkish ss-clear" onClick={() => set({ q: "" })}>Clear</button>}
        {q && <span className="note ss-count">{shown.size} of {index.length} sections</span>}
        {fromLabel && !q && <span className="note ss-count">About the page you came from: <b>{fromLabel}</b></span>}
      </div>
      <div className="gd-wrap">
        <nav className="gd-toc pn" aria-label="Guide contents">
          {GUIDE.map((g) => {
            const secs = g.sections.filter((s) => shown.has(s.id));
            if (!secs.length) return null;
            return (
              <div key={g.title}>
                <h4>{g.title}</h4>
                <ul>
                  {secs.map((s) => (
                    <li key={s.id}><Link to={{ search: q ? `?q=${encodeURIComponent(q)}` : "", hash: s.id }} className={s.id === target ? "on" : undefined}>{s.title}</Link></li>
                  ))}
                </ul>
              </div>
            );
          })}
        </nav>
        <div className="gd-body" ref={body} onClick={onClick}>
          {!q && <p className="gd-intro">{GUIDE_INTRO}</p>}
          {GUIDE.map((g) => {
            const secs = g.sections.filter((s) => shown.has(s.id));
            if (!secs.length) return null;
            return (
              <section key={g.title} className="gd-group">
                <h2>{g.title}</h2>
                {secs.map((s) => <Section key={s.id} s={s} />)}
              </section>
            );
          })}
          {!shown.size && <p className="note">Nothing in the guide matches. <button type="button" className="linkish" onClick={() => set({ q: "" })}>Clear the search</button></p>}
        </div>
      </div>
    </>
  );
}

function Section({ s }: { s: GuideSection }) {
  return (
    <article id={`gd-${s.id}`} className="gd-sec pn">
      <h3>{s.title}{s.pages?.length ? <span className="gd-pages">{s.pages.slice(0, 4).map((p) => <Link key={p} to={p}>{p}</Link>)}</span> : null}</h3>
      {/* Trusted text from guide/content.ts, never API data. */}
      <div className="gd-text" dangerouslySetInnerHTML={{ __html: s.body }} />
    </article>
  );
}
