import type { ReactNode } from "react";
import { cmpSort } from "./listFilter";

/**
 * A sortable column header. `sort` is the list's sort, "key" or "-key" (descending), as in
 * VmList, LunList and Health; the first click sorts the way `first` says ("-" for numbers and
 * counts: biggest first), the next click flips it.
 */
export function SortTh({ id, sort, onSort, children, first = "", className, title }: {
  id: string;
  sort: string;
  onSort: (s: string) => void;
  children: ReactNode;
  first?: "" | "-";
  className?: string;
  title?: string;
}) {
  const on = sort.replace(/^-/, "") === id;
  const desc = sort.startsWith("-");
  return (
    <th className={className} title={title} aria-sort={on ? (desc ? "descending" : "ascending") : undefined}>
      <button type="button" className={on ? "on" : undefined} onClick={() => onSort(on ? (desc ? id : `-${id}`) : `${first}${id}`)}>
        {children}<span className="sortmark" aria-hidden="true">{on ? (desc ? "↓" : "↑") : "↕"}</span>
      </button>
    </th>
  );
}

/** Rows sorted client side by `sort` ("key" or "-key"); `by` maps each key to a value. Unknown key: as is. */
export function sortRows<T>(rows: readonly T[], sort: string, by: Record<string, (r: T) => string | number | undefined>): T[] {
  const k = sort.replace(/^-/, "");
  const f = by[k];
  if (!f) return rows as T[];
  const dir = sort.startsWith("-") ? -1 : 1;
  return rows.map((r, i) => ({ r, i, v: f(r) })).sort((a, b) => cmpSort(a.v, b.v, dir) || a.i - b.i).map((x) => x.r);
}
