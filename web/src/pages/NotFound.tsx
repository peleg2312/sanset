import { Link, useLocation } from "react-router-dom";
import { SearchBox } from "../components/SearchBox";

export function NotFound() {
  const { pathname } = useLocation();
  return (
    <div className="nf">
      <h1>Page not found</h1>
      <p className="note">Nothing at <code>{pathname}</code>.</p>
      <SearchBox hero />
      <nav className="nf-links" aria-label="Go to">
        <Link className="btn sm" to="/">Home</Link>
        <Link className="btn sm" to="/vms">Hosts and VMs</Link>
        <Link className="btn sm" to="/luns">LUNs</Link>
        <Link className="btn sm" to="/fabric">Fabrics and zones</Link>
        <Link className="btn sm" to="/ask">Ask SANset</Link>
      </nav>
    </div>
  );
}
