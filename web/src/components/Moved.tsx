import { Navigate, useLocation, useParams } from "react-router-dom";

/**
 * An old address that has a better page now: /o/array-load is the Performance hub's Array ports tab
 * (/array-ports, same query), /o/lun-vms?naa= is the LUN page (its VMs are listed there).
 * to: a path (the query is kept) or a function of the query.
 */
export function Moved({ to }: { to: string | ((sp: URLSearchParams) => string) }) {
  const { search, hash } = useLocation();
  const dest = typeof to === "string" ? `${to}${search}` : to(new URLSearchParams(search));
  return <Navigate to={`${dest}${hash}`} replace />;
}

/** /devices/<naa> (a guess at the LUN page's address): the LUN page. */
export function DeviceMoved() {
  const { naa = "" } = useParams();
  const { search, hash } = useLocation();
  return <Navigate to={`/luns/${encodeURIComponent(naa)}${search}${hash}`} replace />;
}
