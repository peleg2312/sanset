import { Link } from "react-router-dom";
import { arrayHref, arrayLabel } from "../api";
import { objectHref } from "../links";
import { arrayPortHref } from "../data/objects";

/**
 * An array, PowerFlex system or NetApp cluster name (shown as arrayLabel) that links to its own page.
 * With port (a PowerMax "FA-3D:4"), the link opens that port's page; on other platforms the array's
 * Front end tab with that port marked (?port=), never the whole list to search by eye.
 */
export function ArrayLink({ name, tab, platform, port, children, className, title }: { name: string; tab?: string; platform?: string; port?: string; children?: React.ReactNode; className?: string; title?: string }) {
  if (!name) return null;
  const pmax = platform === "powermax" || (!platform && /^\d{9,}$/.test(name));
  const to = port ? (pmax ? objectHref("pmax-port", { array: name, port }) : objectHref("array", { name, platform, port })) : arrayHref(name, tab, platform);
  return <Link className={className ? `arl ${className}` : "arl"} to={to} title={title ?? (port ? `Open ${port} on ${arrayLabel(name)}` : `Open ${arrayLabel(name)}`)}>{children ?? arrayLabel(name)}</Link>;
}

/** An array port name ("FA-3D:4", NetApp "svm/lif") that opens the port's own page: PowerMax port, NetApp FC LIF,
 *  else the array's Front end tab with the port marked. Plain text when the array is not known. */
export function ArrayPortLink({ array, port, platform, className = "cg-fe" }: { array?: string; port?: string; platform?: string; className?: string }) {
  if (!port) return null;
  if (!array) return <span className={className}>{port}</span>;
  const ontap = platform === "ontap" || platform === "netapp" || (!platform && !/^\d{9,}$/.test(array) && port.includes("/"));
  const to = ontap ? arrayPortHref(array, port, "ontap") : /^\d{9,}$/.test(array) || platform === "powermax" ? objectHref("pmax-port", { array, port }) : objectHref("array", { name: array, platform, port });
  return <Link className={className} to={to} title={`Open ${port} on ${arrayLabel(array)}`}>{port}</Link>;
}
