import { Navigate, useLocation } from "react-router-dom";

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
