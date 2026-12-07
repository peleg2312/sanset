import { NavLink, Outlet } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, type Summary } from "../api";
import { UserMenu } from "./Auth";
import { SearchBox } from "./SearchBox";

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

const soon: [string, string][] = [
  ["SAN flows", "needs MDS analytics"],
  ["OpenShift volumes", "next"],
];

export function Layout() {
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal), refetchInterval: 60_000 });
  const built = sum.data?.Summary.BuiltAt ? new Date(sum.data.Summary.BuiltAt) : null;
  return (
    <>
      <header className="top">
        <a className="brand" href="/" aria-label="SANset home">
          <Logo />
          SANset
        </a>
        <SearchBox />
        <div className="meta">
          {built && <span>Topology as of {built.toLocaleString(undefined, { weekday: "short", day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" })}</span>}
          <span className="pill">Dark site, read-only</span>
          <UserMenu />
        </div>
      </header>
      <div className="hz" aria-hidden="true" />
      <div className="shell">
        <nav className="nav" aria-label="Main">
          <span className="grp">Troubleshoot</span>
          <NavLink to="/" end>Home</NavLink>
          <NavLink to="/vms">Hosts and VMs</NavLink>
          <NavLink to="/luns">LUNs and devices</NavLink>
          <NavLink to="/heatmap">Latency heatmap</NavLink>
          <NavLink to="/fabric">Fabrics and zones</NavLink>
          <NavLink to="/impact">Maintenance impact</NavLink>
          <span className="grp">Plan and clean up</span>
          <NavLink to="/capacity">Capacity</NavLink>
          <NavLink to="/reclaim">Reclaim and risks</NavLink>
          <span className="grp">Platform</span>
          <NavLink to="/sources">Sources and versions</NavLink>
          <span className="grp">Coming next</span>
          {soon.map(([label, when]) => (
            <span key={label} className="soon" aria-disabled="true">
              {label}
              <small>{when}</small>
            </span>
          ))}
        </nav>
        <main>
          <Outlet />
        </main>
      </div>
    </>
  );
}
