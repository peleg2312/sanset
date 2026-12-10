import { Link } from "react-router-dom";
import { arrayHref, arrayLabel } from "../api";

/** An array, PowerFlex system or NetApp cluster name (shown as arrayLabel) that links to its own page. */
export function ArrayLink({ name, tab, platform, children, className, title }: { name: string; tab?: string; platform?: string; children?: React.ReactNode; className?: string; title?: string }) {
  if (!name) return null;
  return <Link className={className ? `arl ${className}` : "arl"} to={arrayHref(name, tab, platform)} title={title ?? `Open ${arrayLabel(name)}`}>{children ?? arrayLabel(name)}</Link>;
}
