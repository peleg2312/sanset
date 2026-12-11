import { Fragment } from "react";
import { Link } from "react-router-dom";

/** The way back up from an object page to its list: "Hosts and VMs › vcsa-prod-03 › app-01". Steps without to are text. */
export function Crumbs({ steps }: { steps: { label: string; to?: string; title?: string }[] }) {
  return (
    <nav className="crumbs" aria-label="Where it sits">
      {steps.map((s, i) => (
        <Fragment key={`${i}-${s.label}`}>
          {i > 0 && <span aria-hidden="true">›</span>}
          {s.to ? <Link to={s.to} title={s.title}>{s.label}</Link> : <span aria-current="page">{s.label}</span>}
        </Fragment>
      ))}
    </nav>
  );
}
