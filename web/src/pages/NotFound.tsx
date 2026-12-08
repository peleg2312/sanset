import { Link, useLocation, useNavigate } from "react-router-dom";
import { SearchBox } from "../components/SearchBox";

export function NotFound() {
  const { pathname } = useLocation();
  const nav = useNavigate();
  // A first-page landing (pasted or stale link) has no history to go back to.
  const canBack = typeof window !== "undefined" && (window.history.state?.idx ?? 0) > 0;
  return (
    <div className="nf">
      <h1>Page not found</h1>
      <p className="note">Nothing at <code>{pathname}</code>. The link may be old or mistyped: search for the object, or open a list.</p>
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
