import { Link } from "react-router-dom";
import { SearchBox } from "../components/SearchBox";

export function NotFound() {
  return (
    <div className="nf">
      <h1>Page not found</h1>
      <p className="note">Search for a VM, host, LUN or datastore instead.</p>
      <SearchBox hero />
      <nav className="nf-links" aria-label="Go to">
        <Link to="/">Home</Link>
        <Link to="/vms">VMs</Link>
        <Link to="/luns">LUNs</Link>
        <Link to="/fabric">Fabrics</Link>
      </nav>
    </div>
  );
}
