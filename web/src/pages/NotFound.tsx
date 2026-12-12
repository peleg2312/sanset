import { Link, useLocation, useNavigate } from "react-router-dom";
import { SearchBox } from "../components/SearchBox";

export function NotFound() {
  const { pathname } = useLocation();
  const nav = useNavigate();
  // A first-page landing (pasted or stale link) has no history to go back to.
  const canBack = typeof window !== "undefined" && (window.history.state?.idx ?? 0) > 0;
  return (
    <div className="nf">
      <div className="nf-head">
        <NoPath />
        <div>
          <h1>Page not found</h1>
          <p className="note">Nothing at <code>{pathname}</code>. The link may be old or mistyped: search for the object, or open a list.</p>
        </div>
      </div>
      <SearchBox hero />
      <nav className="nf-links" aria-label="Go to">
        {canBack && <button type="button" className="btn sm" onClick={() => nav(-1)}>‹ Back</button>}
        <Link className="btn sm" to="/">Home</Link>
        <Link className="btn sm" to="/vms">Hosts and VMs</Link>
        <Link className="btn sm" to="/luns">LUNs</Link>
        <Link className="btn sm" to="/arrays">Arrays</Link>
        <Link className="btn sm" to="/fabric">Fabric</Link>
        <Link className="btn sm" to="/ask">Ask SANset</Link>
      </nav>
    </div>
  );
}

/** A sun on the horizon and two paths, one that stops short: the link leads nowhere. */
function NoPath() {
  return (
    <svg className="nf-art" width="84" height="64" viewBox="0 0 84 64" aria-hidden="true" focusable="false">
      <path className="sun" d="M24 44a18 18 0 0 1 36 0z" />
      <rect className="hl" x="4" y="45" width="76" height="2.5" rx="1.25" />
      <rect className="h2" x="18" y="51" width="48" height="2.5" rx="1.25" />
      <path className="pa" pathLength="1" d="M2 20c14 0 22 6 30 22" fill="none" strokeWidth="2" strokeLinecap="round" />
      <path className="pb" pathLength="1" d="M82 16c-10 0-16 4-20 10" fill="none" strokeWidth="2" strokeLinecap="round" />
      <circle className="gap" cx="60" cy="29" r="2.6" strokeWidth="1.6" />
    </svg>
  );
}
