import { Suspense, useEffect } from "react";
import { Link, NavLink, Outlet, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, fmtDateTime, fmtTime, num, type Estate, type Sources, type Summary } from "../api";
import { UserMenu } from "./Auth";
import { SearchBox } from "./SearchBox";
import { PageBoundary } from "./PageBoundary";
import { Loading } from "./Status";
import { staleLines, useFreshness } from "./Stale";

export function Logo() {
  return (
    <svg width="34" height="28" viewBox="0 0 34 28" aria-hidden="true">
      <defs>
        <linearGradient id="ss-sun" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#f5a524" />
          <stop offset="1" stopColor="#e4572e" />
        </linearGradient>
      </defs>
      <path d="M6 18a11 11 0 0 1 22 0z" fill="url(#ss-sun)" />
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
  luns: "M4 6c0-1.7 3.6-3 8-3s8 1.3 8 3-3.6 3-8 3-8-1.3-8-3z M4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6 M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3",
  heat: "M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z",
  fabric: "M6 6l12 12 M18 6L6 18 M4 4h4v4H4z M16 4h4v4h-4z M4 16h4v4H4z M16 16h4v4h-4z",
  flows: "M3 8c3-3 6 3 9 0s6-3 9 0 M3 16c3-3 6 3 9 0s6-3 9 0",
  ocp: "M12 3l8 4.5v9L12 21l-8-4.5v-9z M12 12l8-4.5 M12 12v9 M12 12L4 7.5",
  impact: "M14.7 6.3a4 4 0 0 0-5.4 5.4L3 18l3 3 6.3-6.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.4-.6-.6-2.4z",
  capacity: "M4 20V10 M10 20V4 M16 20v-7 M22 20H2",
  apps: "M4 4h7v7H4z M13 4h7v7h-7z M4 13h7v7H4z M16.5 13v7 M13 16.5h7",
  reclaim: "M3 12a9 9 0 0 1 15.5-6.2L21 8 M21 3v5h-5 M21 12a9 9 0 0 1-15.5 6.2L3 16 M3 21v-5h5",
  ask: "M4 5h16v11H9l-5 4z M8 9h8 M8 12h5",
  health: "M3 12h4l2-4 3 8 2-4h7 M12 21s-8-4.5-8-11a4.5 4.5 0 0 1 8-2.8A4.5 4.5 0 0 1 20 10c0 6.5-8 11-8 11z",
  checks: "M4 6l2 2 4-4 M4 13l2 2 4-4 M4 20l2 2 4-4 M13 6h8 M13 13h8 M13 20h8",
  neighbours: "M8 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6z M16 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6z M2 20c0-3 2.7-5 6-5s6 2 6 5 M14.5 15.2c.5-.1 1-.2 1.5-.2 3.3 0 6 2 6 5",
  congestion: "M3 12h4l2-5 3 10 2-5h7 M17 8l4 4-4 4",
  switchhealth: "M4 5h16v6H4z M4 13h16v6H4z M7 8h.01 M7 16h.01 M11 8h6 M11 16h6",
  optics: "M3 12h7 M14 12h7 M10 8h4v8h-4z M5 9l-2 3 2 3 M19 9l2 3-2 3",
  replication: "M4 7h11 M12 4l3 3-3 3 M20 17H9 M12 14l-3 3 3 3",
  history: "M12 7v5l3 2 M3.5 12a8.5 8.5 0 1 0 2.5-6 M3 3v4h4",
  change: "M9 4h6v3H9z M7 5H5v16h14V5h-2 M8 12l3 3 5-6",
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

// Browser tab titles: the page's nav label (first path segment), so many open tabs stay tellable apart.
const tabTitle: Record<string, string> = {
  "": "Home", ask: "Ask", vms: "Hosts and VMs", hosts: "Host", luns: "LUNs", ocp: "OpenShift volumes", heatmap: "Latency heatmap",
  neighbours: "Noisy neighbours", replication: "Replication", optics: "Optics", "switch-health": "Switch health", apps: "Apps", fabric: "Fabrics and zones", checks: "Health checks", congestion: "Congestion", flows: "SAN flows",
  history: "What changed", change: "Check a change", impact: "Maintenance impact", capacity: "Capacity", reclaim: "Reclaim and risks",
  health: "Health scores", report: "Daily report", sources: "Sources", settings: "Settings",
};

// Badges are neutral counts; tone "crit" is kept for things that are broken (failing sources).
function Item({ to, icon, label, badge, hint = "to look at", end, tone }: { to: string; icon: string; label: string; badge?: number; hint?: string; end?: boolean; tone?: "crit" | "warn" }) {
  return (
    <NavLink to={to} end={end}>
      <Icon name={icon} />
      <span className="l">{label}</span>
      {badge ? <span className={`bdg${tone ? ` ${tone}` : ""}`} aria-label={`${badge} ${hint}`} title={`${num(badge)} ${hint}`}>{num(badge)}</span> : null}
    </NavLink>
  );
}

export function Layout() {
  const { pathname } = useLocation();
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal), refetchInterval: 60_000 });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), refetchInterval: 60_000, retry: false });
  const src = useQuery({ queryKey: ["sources"], queryFn: ({ signal }) => api<Sources>("/api/sources", signal), refetchInterval: 60_000, retry: false });
  const fresh = useFreshness();
  const stale = (fresh.data?.Sources ?? []).filter((s) => s.Stale);
  const built = sum.data?.Summary.BuiltAt ? new Date(sum.data.Summary.BuiltAt) : null;
  const iss = sum.data?.Summary.Issues ?? {};
  const fabricIssues = (iss.hba_not_logged_in ?? 0) + (iss.hba_not_zoned ?? 0) + (iss.zone_member_offline ?? 0) + (iss.single_fabric ?? 0);
  const sourceIssues = (src.data?.Sources ?? []).filter((s) => s.Status === "late" || s.Status === "failing").length;
  const sourcesFailing = (src.data?.Sources ?? []).some((s) => s.Status === "failing");
  const ageH = built ? (Date.now() - built.getTime()) / 3_600_000 : 0;
  // Same count as the Open problems panel on Home: one per slow storage group, one row for all host-side
  // causes together, one per fabric issue kind, one per late or failing source.
  const cs = est.data?.Causes ?? [];
  const causes = cs.filter((c) => c.Kind === "group").length + (cs.some((c) => c.Kind === "host") ? 1 : 0);
  const open = causes + ["hba_not_logged_in", "single_fabric", "hba_not_zoned"].filter((k) => iss[k]).length + sourceIssues;
  // Detail pages (/vms/vc/name, /luns/naa, /fabric/switch) lead with the object's name.
  useEffect(() => {
    const [first = "", ...rest] = pathname.split("/").filter(Boolean).map((x) => { try { return decodeURIComponent(x); } catch { return x; } });
    const page = tabTitle[first] ?? "Not found";
    const obj = rest.length ? rest[rest.length - 1] : "";
    document.title = `${open ? `(${open}) ` : ""}${obj ? `${obj} · ` : ""}${page} · SANset`;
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
        <div className="meta">
          <span className={`asof${ageH > 2 ? " old" : ""}`} title={built ? `Read-only. Topology built ${fmtDateTime(built)}` : "Read-only"}>
            {built && ageH > 2 ? `Data ${Math.floor(ageH)} h old` : <><span className="ro">Read-only{built ? " · " : ""}</span>{built ? `as of ${fmtTime(built)}` : ""}</>}
            {built && ageH > 2 && <span className="sr-only"> (built {fmtDateTime(built)})</span>}
            {sum.isError && <span className="down" role="status">API not answering</span>}
          </span>
          {stale.length > 0 && (
            <Link className="stale-badge" to="/sources?status=stale" title={staleLines(fresh.data, { types: stale.map((s) => s.Type) }).map((l) => `${l.text}. ${l.detail}`).join("\n")}>
              {stale.length === 1 ? `${stale[0].Name} stale` : `${stale.length} sources stale`}
            </Link>
          )}
          <Link className={`alerts${open ? "" : " calm"}`} to="/#problems">{open ? `${open} open problem${open > 1 ? "s" : ""}` : "No open problems"}</Link>
          <UserMenu />
        </div>
      </header>
      <div className="hz" aria-hidden="true" />
      <div className="shell">
        <nav className="nav" aria-label="Main">
          <span className="grp">Troubleshoot</span>
          <Item to="/" end icon="home" label="Home" />
          <Item to="/ask" icon="ask" label="Ask SANset" />
          <Item to="/vms" icon="vms" label="Hosts and VMs" badge={est.data?.SlowTotal} hint="VMs slow" />
          <Item to="/luns" icon="luns" label="LUNs" />
          <Item to="/ocp" icon="ocp" label="OpenShift volumes" />
          <Item to="/heatmap" icon="heat" label="Latency heatmap" />
          <Item to="/health" icon="health" label="Health scores" />
          <Item to="/neighbours" icon="neighbours" label="Noisy neighbours" />
          <Item to="/replication" icon="replication" label="Replication" />
          <span className="grp">Fabric and change</span>
          <Item to="/fabric" icon="fabric" label="Fabrics and zones" badge={fabricIssues} hint="fabric issues (HBAs, zones, single-fabric VMs)" />
          <Item to="/checks" icon="checks" label="Health checks" />
          <Item to="/congestion" icon="congestion" label="Congestion" />
          <Item to="/optics" icon="optics" label="Optics" />
          <Item to="/switch-health" icon="switchhealth" label="Switch health" />
          <Item to="/flows" icon="flows" label="SAN flows" />
          <Item to="/history" icon="history" label="What changed" />
          <Item to="/change" icon="change" label="Check a change" />
          <Item to="/impact" icon="impact" label="Maintenance impact" />
          <span className="grp">Plan and clean up</span>
          <Item to="/capacity" icon="capacity" label="Capacity" />
          <Item to="/apps" icon="apps" label="Apps" />
          <Item to="/reclaim" icon="reclaim" label="Reclaim and risks" />
          <hr className="sep" />
          <Item to="/report" icon="report" label="Daily report" />
          <Item to="/sources" icon="sources" label="Sources" badge={sourceIssues} hint="sources late or failing" tone={sourcesFailing ? "crit" : undefined} />
          <Item to="/settings" icon="settings" label="Settings" />
        </nav>
        <main id="main" tabIndex={-1}>
          <PageBoundary key={pathname}>
            <Suspense fallback={<Loading what="page" />}><Outlet /></Suspense>
          </PageBoundary>
        </main>
      </div>
    </>
  );
}
