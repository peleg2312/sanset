import { Fragment, useEffect, useMemo, useState, type MouseEvent } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { FilterInput } from "../components/FilterInput";
import { useUrlState } from "../components/urlState";
import { GUIDE, GUIDE_INTRO, GUIDE_PATH, guideFor, type GuideSection } from "../guide/content";
import { forceTheme } from "../theme";
import "../guide/guide.css";

// The SANset guide (/guide): its own page and look, outside the app's menu and top bar (Gilad 2026-12-12: he
// liked the first guide's colours and a separate page). Text in guide/content.ts, shared with the offline guide.
// ?for=<app path> opens the job for that page (the ? button in the top bar); #<id> opens one section; ?q= searches.

const plain = (html: string) => html.replace(/<[^>]+>/g, " ").replace(/&[a-z]+;/g, " ").replace(/\s+/g, " ");
const index = GUIDE.flatMap((g) => g.sections.map((s) => ({ s, text: `${s.title} ${s.when ?? ""} ${plain(s.body)}`.toLowerCase() })));
const matches = (text: string, q: string) => q.toLowerCase().split(/\s+/).filter(Boolean).every((w) => text.includes(w));

const Logo = () => (
  <svg width="30" height="30" viewBox="0 0 32 32" aria-hidden="true"><path d="M4 20a12 12 0 0 1 24 0z" fill="#e8902a" /><rect x="2" y="22" width="28" height="3" rx="1.5" fill="#1e1b2e" /></svg>
);

export function GuidePage() {
  const [{ q, for: from }, set] = useUrlState({ q: "", for: "" });
  const { hash, search } = useLocation();
  const nav = useNavigate();
  const shown = useMemo(() => new Set(index.filter((x) => !q || matches(x.text, q)).map((x) => x.s.id)), [q]);
  const target = hash ? decodeURIComponent(hash.slice(1)) : from ? guideFor(from) : undefined;

  // The guide keeps its own light look, whatever theme the app uses. The tab title stays "SANset" (as on every page).
  useEffect(() => {
    forceTheme("light");
    document.title = "SANset";
    return () => forceTheme(null);
  }, []);

  // The contents mark the card being read while you scroll (not only the one opened by a link or the ? button).
  const [reading, setReading] = useState("");
  useEffect(() => {
    // The card being read: the first whose bottom is still below the top 80 px (a card scrolled to with a link sits
    // 16 px down, so the one before it, a sliver above, does not count).
    let raf = 0;
    const pick = () => {
      raf = 0;
      const c = Array.from(document.querySelectorAll<HTMLElement>(".gx-card")).find((el) => el.getBoundingClientRect().bottom > 80);
      // At the page's end the last short cards cannot reach the top: the one opened from the contents wins there.
      const atEnd = window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 2;
      setReading(atEnd && target ? target : c?.id ?? "");
    };
    const later = () => { if (!raf) raf = requestAnimationFrame(pick); };
    pick();
    window.addEventListener("scroll", later, { passive: true });
    return () => { window.removeEventListener("scroll", later); cancelAnimationFrame(raf); };
  }, [shown, target]);
  const on = reading || target;

  useEffect(() => {
    if (!target) return;
    const el = document.getElementById(target);
    if (!el) return;
    el.scrollIntoView({ block: "start" });
    el.classList.add("hit");
    const t = setTimeout(() => el.classList.remove("hit"), 1600);
    return () => clearTimeout(t);
  }, [target, q]);

  // Links in the text are plain <a href="/path">: open app pages without reloading.
  const onClick = (e: MouseEvent<HTMLElement>) => {
    const a = (e.target as HTMLElement).closest("a");
    const href = a?.getAttribute("href");
    if (!a || !href || e.metaKey || e.ctrlKey || e.shiftKey || a.target) return;
    if (href.startsWith("/") && !href.startsWith("/api/")) {
      e.preventDefault();
      nav(href);
    }
  };

  const back = from && from !== "/guide" ? from : "/";
  return (
    <div className="gx">
      <nav className="gx-toc" aria-label="Guide contents">
        <Link className="gx-brand" to="/guide"><Logo />SANset guide</Link>
        <Link className="gx-back" to={back}>← Back to SANset</Link>
        <FilterInput className="gx-search" value={q} placeholder="Search the guide" aria-label="Search the guide" onCommit={(v) => set({ q: v })} />
        {q && <p className="gx-count">{shown.size} of {index.length} found</p>}
        <ol>
          {GUIDE.map((g) => {
            const secs = g.sections.filter((s) => shown.has(s.id));
            if (!secs.length) return null;
            return (
              <Fragment key={g.id}>
                <li className="grp">{g.title}</li>
                {secs.map((s) => <li key={s.id}><Link to={{ search, hash: s.id }} className={s.id === on ? "on" : undefined} aria-current={s.id === on ? "location" : undefined}>{s.title}</Link></li>)}
              </Fragment>
            );
          })}
        </ol>
      </nav>
      <main className="gx-main" onClick={onClick}>
        {!q && (
          <section className="gx-hero">
            <h1>SANset guide</h1>
            <p>{GUIDE_INTRO}</p>
            <div className="gx-path" aria-label="The path SANset maps">
              {GUIDE_PATH.map((p, i) => <Fragment key={p}>{i > 0 && <i>→</i>}<span>{p}</span></Fragment>)}
            </div>
          </section>
        )}
        {GUIDE.map((g) => {
          const secs = g.sections.filter((s) => shown.has(s.id));
          if (!secs.length) return null;
          return (
            <section key={g.id}>
              <h2>{g.title}</h2>
              {g.lead && !q && <p className="gx-lead">{g.lead}</p>}
              {secs.map((s) => <Card key={s.id} s={s} />)}
            </section>
          );
        })}
        {!shown.size && <p className="gx-none">Nothing in the guide matches. <button type="button" className="linkish" onClick={() => set({ q: "" })}>Clear the search</button></p>}
      </main>
    </div>
  );
}

function Card({ s }: { s: GuideSection }) {
  return (
    <article id={s.id} className="gx-card">
      <h3>{s.title}</h3>
      {s.when && <p className="gx-when"><b>Use it when</b> {s.when}</p>}
      {/* Trusted text from guide/content.ts, never API data. */}
      <div className="gx-text" dangerouslySetInnerHTML={{ __html: s.body }} />
    </article>
  );
}
