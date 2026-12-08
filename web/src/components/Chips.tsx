import { num } from "../format";
import type { Opt } from "./Select";

/**
 * Filter chips: a row of small toggles (Fabric A/B, platform, state). Single select by default
 * (a click on the active chip turns it off, so "" means all); `multi` keeps a set, written as
 * "a,b" so it fits one URL parameter. An active chip shows "×".
 */
export function Chips({ value, onChange, options, label, multi, className }: {
  value: string;
  onChange: (v: string) => void;
  options: Opt[];
  label: string;
  multi?: boolean;
  className?: string;
}) {
  const on = new Set(multi ? value.split(",").filter(Boolean) : value ? [value] : []);
  const flip = (v: string) => {
    if (!multi) return onChange(on.has(v) ? "" : v);
    const s = new Set(on);
    if (s.has(v)) s.delete(v); else s.add(v);
    onChange(options.map((o) => o.value).filter((x) => s.has(x)).join(","));
  };
  return (
    <div className={`ss-chips${className ? ` ${className}` : ""}`} role="group" aria-label={label}>
      {options.map((o) => {
        const a = on.has(o.value);
        return (
          <button key={o.value} type="button" className="ss-chip" aria-pressed={a} disabled={!a && o.count === 0}
            title={a ? `Remove filter: ${o.label}` : undefined} onClick={() => flip(o.value)}>
            {o.label}
            {o.count != null && <span className="ss-n">{num(o.count)}</span>}
            {a && <span className="ss-x" aria-hidden="true">×</span>}
          </button>
        );
      })}
    </div>
  );
}
