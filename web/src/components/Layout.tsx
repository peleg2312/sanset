import { Suspense, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type CSSProperties, type RefObject } from "react";
import { Link, NavLink, Outlet, useLocation } from "react-router-dom";
import { onlineManager } from "@tanstack/react-query";
import { ApiError, fmtDateTime, fmtTime, num, srcName } from "../api";
import { useOpenProblems } from "./openProblems";
import { UserMenu, useSignedIn } from "./Auth";
import { ThemeMenu } from "./ThemeMenu";
import { SearchBox } from "./SearchBox";
import { SiteEmptyNote, SitePicker } from "./SitePicker";
import { PageBoundary } from "./PageBoundary";
import { Loading } from "./Status";
import { staleLines, useFreshness } from "./Stale";
import { GameBanner } from "./GameBanner";
import { hubs, isPagePath, pageFor, sections as allSections, type PageInfo } from "./pages";
import { has, NotConfigured, nothing, storage, usePresent } from "./present";
import { hubKeep } from "../links";
import { useLastUpdate } from "../live";
import { setProblemDot } from "../favicon";

export function Logo() {
  return (
    <svg className="logo" width="34" height="28" viewBox="0 0 34 28" aria-hidden="true">
      <defs>
        <linearGradient id="ss-sun" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#f5a524" />
          <stop offset="1" stopColor="#e4572e" />
        </linearGradient>
        {/* The sun rises once from behind the horizon on first load (polish/shell.css .logo-sun). */}
        <clipPath id="ss-sky"><rect x="0" y="0" width="34" height="19" /></clipPath>
      </defs>
      <g clipPath="url(#ss-sky)"><path className="logo-sun" d="M6 18a11 11 0 0 1 22 0z" fill="url(#ss-sun)" /></g>
      <rect x="1" y="19.5" width="32" height="2" rx="1" fill="#e4572e" />
      <rect x="5" y="23" width="24" height="2" rx="1" fill="#9c2f6b" />
      <rect x="10" y="26" width="14" height="2" rx="1" fill="#5b3f9c" />
    </svg>
  );
}

// Icons from the mockup (24x24 strokes).
const icons: Record<string, string> = {
  home: "M3 11l9-7 9 7v9a1 1 0 0 1-1 1h-5v-6h-6v6H4a1 1 0 0 1-1-1z",
  vms: "M3 5h18v11H3z M8 20h8 M12 16v4",
  arrays: "M3 4h18v5H3z M3 10h18v5H3z M3 16h18v5H3z M6 6.5h.01 M6 12.5h.01 M6 18.5h.01 M10 6.5h8 M10 12.5h8 M10 18.5h8",
  luns: "M4 6c0-1.7 3.6-3 8-3s8 1.3 8 3-3.6 3-8 3-8-1.3-8-3z M4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6 M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3",
  heat: "M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z",
  fabric: "M6 6l12 12 M18 6L6 18 M4 4h4v4H4z M16 4h4v4h-4z M4 16h4v4H4z M16 16h4v4h-4z",
  flows: "M3 8c3-3 6 3 9 0s6-3 9 0 M3 16c3-3 6 3 9 0s6-3 9 0",
  ocp: "M12 3l8 4.5v9L12 21l-8-4.5v-9z M12 12l8-4.5 M12 12v9 M12 12L4 7.5",
  impact: "M14.7 6.3a4 4 0 0 0-5.4 5.4L3 18l3 3 6.3-6.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.4-.6-.6-2.4z",
  capacity: "M4 20V10 M10 20V4 M16 20v-7 M22 20H2",
  whatif: "M4 17l5-5 4 4 7-8 M15 8h5v5 M4 21h16",
  reclaim: "M3 12a9 9 0 0 1 15.5-6.2L21 8 M21 3v5h-5 M21 12a9 9 0 0 1-15.5 6.2L3 16 M3 21v-5h5",
  ask: "M4 5h16v11H9l-5 4z M8 9h8 M8 12h5",
  incidents: "M12 3l9 16H3z M12 10v4 M12 17v.01 M3 21h18",
  gameday: "M6 8h12a3 3 0 0 1 3 3v3a3 3 0 0 1-5 2l-1-1H9l-1 1a3 3 0 0 1-5-2v-3a3 3 0 0 1 3-3z M8 10v3 M6.5 11.5h3 M15 11h.01 M17 13h.01",
  investigate: "M10 4a6 6 0 1 0 0 12a6 6 0 1 0 0-12 M14.5 14.5L20 20 M8 10h4 M10 8v4",
  health: "M3 12h4l2-4 3 8 2-4h7 M12 21s-8-4.5-8-11a4.5 4.5 0 0 1 8-2.8A4.5 4.5 0 0 1 20 10c0 6.5-8 11-8 11z",
  checks: "M4 6l2 2 4-4 M4 13l2 2 4-4 M4 20l2 2 4-4 M13 6h8 M13 13h8 M13 20h8",
  neighbours: "M8 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6z M16 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6z M2 20c0-3 2.7-5 6-5s6 2 6 5 M14.5 15.2c.5-.1 1-.2 1.5-.2 3.3 0 6 2 6 5",
  congestion: "M3 12h4l2-5 3 10 2-5h7 M17 8l4 4-4 4",
  switchhealth: "M4 5h16v6H4z M4 13h16v6H4z M7 8h.01 M7 16h.01 M11 8h6 M11 16h6",
  switchconfig: "M6 4h9l3 3v13H6z M9 10h6 M9 13h6 M9 16h3",
  optics: "M3 12h7 M14 12h7 M10 8h4v8h-4z M5 9l-2 3 2 3 M19 9l2 3-2 3",
  qos: "M4 18a8 8 0 1 1 16 0 M12 18l4.5-6 M4 18h16 M7.5 11.5l1 1 M12 8v1.5 M16.5 11.5l-1 1",
  replication: "M4 7h11 M12 4l3 3-3 3 M20 17H9 M12 14l-3 3 3 3",
  ransomware: "M12 3l8 3v6c0 4.5-3.4 8-8 9-4.6-1-8-4.5-8-9V6z M9 12h6v5H9z M10 12v-2a2 2 0 0 1 4 0v2",
  advisories: "M12 3L2 20h20z M12 10v5 M12 18h.01",
  interop: "M4 4h6v3a2 2 0 1 0 4 0V4h6v6h-3a2 2 0 1 0 0 4h3v6H4z",
  events: "M4 4h16v16H4z M7 8h10 M7 12h6 M7 16h8",
  history: "M12 7v5l3 2 M3.5 12a8.5 8.5 0 1 0 2.5-6 M3 3v4h4",
  rollouts: "M4 18h4v-4H4z M10 18h4V10h-4z M16 18h4V6h-4z M3 21h18",
  change: "M9 4h6v3H9z M7 5H5v16h14V5h-2 M8 12l3 3 5-6",
  alerts: "M6 16V11a6 6 0 0 1 12 0v5l2 2H4z M10 21h4",
  sources: "M9 2v6 M15 2v6 M6 8h12v4a6 6 0 0 1-12 0z M12 18v4",
  report: "M6 3h9l4 4v14H6z M14 3v5h5 M9 12h7 M9 16h7",
  settings: "M4 6h10 M18 6h2 M16 4v4 M4 12h4 M12 12h8 M10 10v4 M4 18h12 M18 18h2 M18 16v4",
};

export function Icon({ name }: { name: string }) {
  return (
    <svg className="ic" viewBox="0 0 24 24" aria-hidden="true">
      <path d={icons[name]} />
    </svg>
  );
}

// A sliding marker under the current link of a menu or tab bar: placed with transform only, so moving it costs
// no layout. It sits in the container's own coordinates (the container is its offsetParent), so it scrolls with it.
// "bar": a thin line under the link, sized with scaleX; "pill": a block behind the link, sized directly.
function useSlider(box: RefObject<HTMLElement | null>, ind: RefObject<HTMLElement | null>, kind: "bar" | "pill", deps: unknown[]) {
  useLayoutEffect(() => {
    const el = box.current, mk = ind.current;
    if (!el || !mk) return;
    const place = () => {
      const a = el.querySelector<HTMLElement>("a.active");
      if (!a || a.offsetParent !== el) { mk.style.opacity = "0"; el.classList.remove("ind-on"); return; }
      const x = a.offsetLeft, y = a.offsetTop, w = a.offsetWidth, h = a.offsetHeight;
      if (kind === "bar") mk.style.transform = `translate(${x}px, ${y + h - 3}px) scaleX(${w / 100})`;
      else { mk.style.width = `${w}px`; mk.style.height = `${h}px`; mk.style.transform = `translate(${x}px, ${y}px)`; }
      mk.style.opacity = "1";
      el.classList.add("ind-on");
    };
    place();
    // First placement is instant; later ones glide (the class turns the transition on after the first frame).
    const raf = requestAnimationFrame(() => mk.classList.add("glide"));
    const ro = new ResizeObserver(place);
    ro.observe(el);
    for (const c of Array.from(el.children)) ro.observe(c);
    return () => { cancelAnimationFrame(raf); ro.disconnect(); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);
}

// A hub's pages share one menu entry: the first page of each hub in a section stands for it.
function menuItems(pages: PageInfo[]): PageInfo[] {
  const seen = new Set<string>();
  return pages.filter((p) => !p.hub || (!seen.has(p.hub) && !!seen.add(p.hub)));
}

// The tabs above a hub's pages (Fabric: Fabrics and zones, Congestion, Optics...). Only on the list pages
// themselves: an object page under them (/fabric/<switch>) has its own tabs.
function HubTabs({ hub, pages, pathname, search }: { hub: string; pages: PageInfo[]; pathname: string; search: string }) {
  const box = useRef<HTMLElement>(null), ind = useRef<HTMLSpanElement>(null);
  useSlider(box, ind, "bar", [pathname]);
  if (pages.length < 2 || (pathname.split("/").filter(Boolean).length > 1 && !isPagePath(pathname))) return null;
  const keep = hubKeep(search);
  // end: /fabric is not also "active" on /fabric/fi (its own tab).
  const link = (p: PageInfo) => <NavLink key={p.path} to={p.path + keep} title={p.purpose} end>{p.label}</NavLink>;
  // Big hubs (Fabric) group their tabs under small headings; a page with no group goes last.
  const named = hubs[hub]?.groups ?? [];
  const groups = named.length ? [...named, ...(pages.some((p) => !named.includes(p.tab ?? "")) ? [""] : [])] : [];
  return (
    <nav ref={box} className={`hubtabs${groups.length ? " grouped" : ""}`} aria-label={hubs[hub]?.label ?? hub}>
      <span ref={ind} className="tab-ind" aria-hidden="true" />
      {!groups.length && <span className="hubtabs-t">{hubs[hub]?.label}</span>}
      {groups.length ? groups.map((g) => (
        <div key={g} className="hubtabs-g" role="group" aria-label={g}>
          <span className="hubtabs-gl" aria-hidden="true">{g}</span>
          <div>{pages.filter((p) => (p.tab ?? "") === g).map(link)}</div>
        </div>
      )) : pages.map(link)}
    </nav>
  );
}

// Every section starts open (Gilad's choice); the menu scrolls if it does not fit.
// On short laptop screens a section can be folded to its title by hand; the section
// of the open page (plus Start here) always stays open.
const shortQuery = "(min-width: 1101px) and (max-height: 1199px)";
function useShortScreen(): boolean {
  return useSyncExternalStore(
    (cb) => { const m = window.matchMedia(shortQuery); m.addEventListener("change", cb); return () => m.removeEventListener("change", cb); },
    () => window.matchMedia(shortQuery).matches,
    () => false,
  );
}

// Badges are neutral counts; tone "crit" is kept for things that are broken (failing sources).
function Item({ to, icon, label, purpose, badge, hint = "to look at", end, tone, plus, on }: { to: string; icon: string; label: string; purpose: string; badge?: number; hint?: string; end?: boolean; tone?: "crit" | "warn"; plus?: boolean; on?: boolean }) {
  return (
    <NavLink to={to} end={end} title={`${label}: ${purpose}`} className={({ isActive }) => (isActive || on ? "active" : "")} aria-current={on ? "page" : undefined}>
      <Icon name={icon} />
      <span className="l">{label}</span>
      {badge ? <span className={`bdg${tone ? ` ${tone}` : ""}`} aria-label={`${plus ? "at least " : ""}${badge} ${hint}`} title={`${plus ? "At least " : ""}${num(badge)} ${hint}`}>{num(badge)}{plus ? "+" : ""}</span> : null}
    </NavLink>
  );
}

// The nav sticks to the top of the window; while the header is still on screen it starts lower, so
// its height is the window less what shows of the header (--nav-off). Else its last items sit below
// the window's edge, out of reach of its own scrollbar.
function useNavOffset() {
  useEffect(() => {
    const top = document.querySelector<HTMLElement>("header.top");
    if (!top) return;
    let raf = 0;
    const set = () => {
      raf = 0;
      const off = Math.max(0, Math.round(top.getBoundingClientRect().bottom));
      document.documentElement.style.setProperty("--nav-off", `${off}px`);
    };
    const later = () => { if (!raf) raf = requestAnimationFrame(set); };
    set();
    window.addEventListener("scroll", later, { passive: true });
    window.addEventListener("resize", later);
    const ro = new ResizeObserver(later);
    ro.observe(top);
    return () => { window.removeEventListener("scroll", later); window.removeEventListener("resize", later); ro.disconnect(); cancelAnimationFrame(raf); };
  }, []);
}

// On a short window the menu scrolls inside itself; opening a page low in it (Settings, a deep link) would leave
// its own entry out of sight. Bring the active entry into the menu's view, without moving the page.
function useActiveInView(pathname: string, items: number) {
  useEffect(() => {
    const nav = document.querySelector<HTMLElement>("nav.nav");
    const a = nav?.querySelector<HTMLElement>("a.active");
    if (!nav || !a || nav.scrollHeight <= nav.clientHeight) return;
    const r = a.getBoundingClientRect(), n = nav.getBoundingClientRect();
    if (r.bottom > n.bottom) nav.scrollTop += r.bottom - n.bottom + 12;
    else if (r.top < n.top) nav.scrollTop -= n.top - r.top + 12;
  }, [pathname, items]);
}

// The menu fits the window with no inner scroll on short laptop screens (760-1000 px tall): rows share the height
// left after the headings (polish/shell.css uses --nav-rows and --nav-grps), between 22 and 30 px each.
function navFit(sections: { title: string; pages: PageInfo[] }[], short: boolean, here: string | undefined, folded: Set<string>): CSSProperties {
  const rows = sections.reduce((n, sec, i) => n + (!short || i === 0 || sec.title === here || !folded.has(sec.title) ? menuItems(sec.pages).length : 0), 0);
  return { "--nav-rows": Math.max(rows, 1), "--nav-grps": sections.length } as CSSProperties;
}

// The browser has no network: queries wait (they do not fail), so the page would show skeletons with no reason.
const useOnline = () => useSyncExternalStore(onlineManager.subscribe.bind(onlineManager), () => onlineManager.isOnline());

export function Layout() {
  useNavOffset();
  const online = useOnline();
  const { pathname, search } = useLocation();
  const short = useShortScreen();
  // Pages for source kinds the site does not have leave the menu (present.tsx).
  const present = usePresent();
  const sections = allSections.map((sec) => ({ ...sec, pages: sec.pages.filter((p) => has(present, p.needs)) })).filter((sec) => sec.pages.length > 0);
  useActiveInView(pathname, sections.reduce((n, sec) => n + sec.pages.length, 0));
  const cur = pageFor(pathname);
  const absent = cur && !has(present, cur.needs) ? cur : undefined;
  const here = sections.find((sec) => sec.pages.some((p) => p === pageFor(pathname)))?.title;
  const [folded, setFolded] = useState<Set<string>>(() => new Set());
  const navBox = useRef<HTMLElement>(null), navInd = useRef<HTMLSpanElement>(null);
  useSlider(navBox, navInd, "pill", [pathname, folded, short, sections.length]);
  const toggle = (t: string) => setFolded((o) => { const n = new Set(o); if (n.has(t)) n.delete(t); else n.add(t); return n; });
  // One count of open problems, the same as Home's verdict and "Needs you now" (components/openProblems.ts).
  const { sum, parts, counts } = useOpenProblems(present);
  const cn = counts.data?.Counts ?? {};
  const fresh = useFreshness();
  const stale = (fresh.data?.Sources ?? []).filter((s) => s.Stale);
  const built = sum.data?.Summary?.BuiltAt ? new Date(sum.data.Summary?.BuiltAt) : null;
  // Menu badges: one count each from the server (internal/api/counts.go, docs/counts.md); its label is the tooltip.
  // A count whose data was not read shows no badge (never a 0 that reads as fine).
  const badge = (k: string, tone?: "crit" | "warn"): [number | undefined, ("crit" | "warn")?, string?] =>
    cn[k]?.Known ? [cn[k].N, tone, cn[k].Label.replace(/^(at least )?[\d,]+ /, "")] : [undefined];
  const badges: Record<string, [number | undefined, ("crit" | "warn")?, string?]> = {
    "/vms": badge("vms_slow"),
    "/fabric": badge("fabric_setup"),
    "/sources": badge("sources_attention", cn.sources_attention?.Crit ? "crit" : undefined),
  };
  const ageH = built ? (Date.now() - built.getTime()) / 3_600_000 : 0;
  const open = parts.total;
  // Not a green "No open problems" when the counts could not be read: no topology yet (first start, or an API
  // newer than the collector's snapshot during an upgrade), the API down, or latency unreadable with nothing else open.
  const unknown = sum.isError || counts.isError || (!open && (counts.isPending || cn.open_problems?.Known === false));
  const noSnap = sum.error instanceof ApiError && sum.error.status === 503;
  const updated = useLastUpdate();
  const signedIn = useSignedIn();
  // The tab title is just "SANset" on every page (Gilad 2026-12-10); open problems show as a red dot on the icon.
  useEffect(() => {
    document.title = "SANset";
    setProblemDot(open > 0);
  }, [pathname, open]);
  return (
    <>
      <a className="skip" href="#main" onClick={(ev) => { ev.preventDefault(); document.getElementById("main")?.focus(); }}>Skip to content</a>
      <header className="top">
        <Link className="brand" to="/" aria-label="SANset home">
          <Logo />
          <span className="wm">SAN<b>set</b></span>
        </Link>
        <SearchBox />
        {/* The right side: status (problems, and a late-source chip only when something is late), the site, then
            quiet icon buttons and the user. Popovers: components/HeaderPop.tsx; look: polish/topbar.css. */}
        <div className={`meta${signedIn ? " has-user" : ""}`}>
          {(() => {
            const late = (built && ageH > 2) || stale.length > 0;
            const freshTip = [
              "Read-only: SANset never changes a source system.",
              built ? `Inventory built ${fmtDateTime(built)}${ageH > 2 ? ` (${Math.floor(ageH)} h old)` : ""}.` : "No inventory built yet.",
              updated > 0 ? `Pages updated ${fmtTime(updated)}; they update on their own about once a minute.` : "",
            ].filter(Boolean).join("\n");
            const down = !online ? "Offline" : sum.isError ? (noSnap ? "No topology yet" : "API not answering") : "";
            const downTip = !online ? "This computer has no network. Pages update when it is back." : sum.isError ? String(sum.error) : "";
            const problemsTip = unknown && !open ? "The problem counts could not be read" : cn.open_problems ? [cn.open_problems.Label, ...(cn.open_problems.Parts ?? []).map((x) => x.Label)].join("\n") : "";
            const pill = nothing(present) ? <Link className="alerts calm unk" to="/sources">No sources configured</Link>
              : !has(present, ["VMware", ...storage, "MDS", "UCS", "OpenShift"]) ? <Link className="alerts calm unk" to="/sources">Nothing to map yet</Link>
              : <Link className={`alerts${open ? "" : unknown ? " calm unk" : " calm"}`} to="/#problems" title={[problemsTip, late ? "" : freshTip].filter(Boolean).join("\n\n")}>
                <span>{open ? <><b>{num(open)}</b><span className="al-w"> open</span> problem{open > 1 ? "s" : ""}</> : unknown ? (counts.isPending && !sum.isError ? "Checking…" : "Problems not known") : "No open problems"}</span>
              </Link>;
            return <>
              {down ? <span className="late-chip down" role="status" title={downTip}><span>{down}</span></span>
                : late ? (
                  <Link className="late-chip" to={stale.length ? "/sources?status=stale" : "/sources"}
                    title={[...(stale.length ? staleLines(fresh.data, { types: stale.map((s) => s.Type) }).map((l) => `${l.text}. ${l.detail}`) : []), freshTip].join("\n")}>
                    <span>{stale.length === 1 ? `${srcName(stale[0].Name)} late` : stale.length > 1 ? `${stale.length} sources late` : `Inventory ${Math.floor(ageH)} h old`}</span>
                  </Link>
                ) : null}
              {pill}
            </>;
          })()}
          <SitePicker />
          <span className="hsep" aria-hidden="true" />
          <Link className="hb-icon help-pick" to={pathname === "/guide" ? "/guide" : `/guide?for=${encodeURIComponent(pathname)}`} title="Guide: how this page works" aria-label="Guide: how this page works"><svg className="ic" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18z M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.6.3-1 .8-1 1.5v.7 M12 17h.01" /></svg></Link>
          <ThemeMenu />
          <UserMenu />
        </div>
      </header>
      <div className="hz" aria-hidden="true" />
      <div className="shell">
        <nav ref={navBox} className={`nav${short ? " folds" : ""}`} aria-label="Main" style={navFit(sections, short, here, folded)}>
          <span ref={navInd} className="nav-ind" aria-hidden="true" />
          {sections.map((sec) => {
            const isOpen = !short || sec.title === sections[0].title || sec.title === here || !folded.has(sec.title);
            const count = sec.pages.reduce((n, p) => n + (badges[p.path]?.[1] ? badges[p.path]?.[0] ?? 0 : 0), 0);
            return (
              <div className={`sec${isOpen ? "" : " shut"}`} key={sec.title}>
                {short && sec.title !== sections[0].title && sec.title !== here ? (
                  <button type="button" className="grp" aria-expanded={isOpen} onClick={() => toggle(sec.title)}>
                    {sec.title}
                    {!isOpen && count > 0 && <span className="bdg">{count}</span>}
                    <span className="chev" aria-hidden="true">{isOpen ? "−" : "+"}</span>
                  </button>
                ) : (
                  <span className="grp">{sec.title}</span>
                )}
                {isOpen && menuItems(sec.pages).map((p) => {
                  const b = badges[p.path];
                  const h = p.hub ? hubs[p.hub] : undefined;
                  return <Item key={p.path} to={p.path} end={p.path === "/"} icon={h?.icon ?? p.icon} label={h?.label ?? p.label} purpose={h?.purpose ?? p.purpose} badge={b?.[0]} tone={b?.[1]} hint={b?.[2]} plus={p.path === "/vms" && !!cn.vms_slow?.AtLeast}
                    on={!!p.hub && cur?.hub === p.hub} />;
                })}
              </div>
            );
          })}
        </nav>
        <main id="main" tabIndex={-1}>
          <GameBanner />
          <SiteEmptyNote />
          {/* Outside the per-page boundary, keyed on the hub: moving between a hub's pages keeps the bar, so its
              marker glides to the new tab and the bar does not fade in again with the page. */}
          {!absent && cur?.hub && <HubTabs key={cur.hub} hub={cur.hub} pages={sections.flatMap((sec) => sec.pages).filter((p) => p.hub === cur.hub)} pathname={pathname} search={search} />}
          <PageBoundary key={pathname}>
            {absent ? <NotConfigured title={absent.label} needs={absent.needs ?? []} /> : <Suspense fallback={<Loading what="page" />}><Outlet /></Suspense>}
          </PageBoundary>
        </main>
      </div>
    </>
  );
}
