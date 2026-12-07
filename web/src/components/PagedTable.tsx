import { useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type RefObject } from "react";
import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { useVirtualizer } from "@tanstack/react-virtual";
import { flexRender, getCoreRowModel, useReactTable, type ColumnDef } from "@tanstack/react-table";
import { api, num, type Page } from "../api";
import { Failed } from "./Status";
import "../pages/storage.css";

const PAGE = 100;

// Scroll position per query key, so Back returns to the same row. Module-level: it outlives the page.
const scrollAt = new Map<string, number>();

// At least 1280 px wide: pages show their optional columns (read latency, 24 h line, vCenter) only then,
// so a 1180 px laptop gets no sideways scroll.
const wideMQ = window.matchMedia("(min-width: 1280px)");
export const useWide = () => useSyncExternalStore((cb) => { wideMQ.addEventListener("change", cb); return () => wideMQ.removeEventListener("change", cb); }, () => wideMQ.matches);

/**
 * The element's top in the page, kept current, so a scroll box can run to the bottom of the viewport:
 * height calc(100dvh - top - 16px). Content above (KPIs, causes) can load later and push it down.
 */
export function useFillTop(el: RefObject<HTMLElement | null>, on = true) {
  const [top, setTop] = useState(0);
  useLayoutEffect(() => {
    if (!on) return;
    const measure = () => { if (el.current) setTop(Math.round(el.current.getBoundingClientRect().top + window.scrollY)); };
    measure();
    window.addEventListener("resize", measure);
    const ro = new ResizeObserver(measure);
    ro.observe(document.body);
    return () => { window.removeEventListener("resize", measure); ro.disconnect(); };
  }, [on, el]);
  return top;
}

// PagedTable shows a server-paged, server-sorted list with a virtualised
// body: only the visible rows are in the DOM and the next page loads as you
// scroll, so 36k VMs stay fast. Columns take their width from the column's `size`
// (a weight, table-layout fixed) so they do not shift as rows load.
// While the first page loads it shows skeleton rows at the row height; while a new
// sort or filter loads it keeps the old rows, faded, so the table never jumps.
// Without a `height` the box fills the viewport below its own top (one scrollbar, as many rows as fit).
export function PagedTable<T>(props: {
  queryKey: unknown[];
  url: (offset: number, limit: number) => string;
  columns: ColumnDef<T, unknown>[];
  sort: string;
  onSort: (key: string) => void;
  sortable: Record<string, string>; // column id -> server sort key; "-key" sorts descending on the first click (latency, counts)
  label: string;
  height?: number;
  onClear?: () => void; // a filter is on: the line above the table says "N match"; "Clear filters" in the empty state
  note?: string; // the line above the table while no filter is on (default: the row count)
  rowHeight?: number; // first guess per row; rows are measured once drawn
  fit?: boolean; // one-line cells that end in an ellipsis: columns may shrink to 75% of their size before the box scrolls sideways
}) {
  const { queryKey, url, columns, sort, onSort, sortable, label, rowHeight = 55 } = props;
  const key = JSON.stringify(queryKey);
  const q = useInfiniteQuery({
    queryKey,
    // Keep showing the old rows while a new sort or filter loads, instead of a blank table.
    placeholderData: keepPreviousData,
    // Inventory changes hourly at most; Back within 5 minutes reuses the loaded pages.
    staleTime: 5 * 60_000,
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) => api<Page<T>>(url(pageParam, PAGE), signal),
    getNextPageParam: (last, all) => {
      const loaded = all.length * PAGE;
      return loaded < last.Total ? loaded : undefined;
    },
  });
  const rows = useMemo(() => q.data?.pages.flatMap((p) => p.Rows) ?? [], [q.data]);
  const total = q.data?.pages[0]?.Total ?? 0;
  const table = useReactTable({ data: rows, columns, getCoreRowModel: getCoreRowModel(), manualSorting: true });
  const box = useRef<HTMLDivElement>(null);
  const top = useFillTop(box, props.height == null);
  const v = useVirtualizer({
    count: rows.length,
    getScrollElement: () => box.current,
    estimateSize: () => rowHeight,
    overscan: 12,
    initialOffset: () => scrollAt.get(key) ?? 0,
  });
  // Restore the saved offset for this key once its own rows (not the previous key's) are in;
  // a new sort or filter without a saved offset starts at the top.
  const restore = useRef<{ key: string; to: number } | null>(null);
  if (restore.current?.key !== key) restore.current = { key, to: scrollAt.get(key) ?? 0 };
  const items = v.getVirtualItems();
  // Rows drawn: on the first render the virtualizer has no scroll element yet and draws none, so the
  // box is too short to scroll and setting scrollTop would clamp to 0 (Back lost its place on the VM list).
  const drawn = items.length > 0 || rows.length === 0;
  useLayoutEffect(() => {
    const r = restore.current;
    if (!box.current || !r || r.to < 0) return;
    if (q.isPlaceholderData) {
      box.current.scrollTop = 0;
      return;
    }
    if (q.isSuccess && drawn) {
      box.current.scrollTop = r.to;
      r.to = -1;
    }
  }, [key, q.isPlaceholderData, q.isSuccess, drawn]);
  const onScroll = () => {
    if (box.current && restore.current?.to === -1) scrollAt.set(key, box.current.scrollTop);
  };
  const last = items[items.length - 1];
  const nearEnd = !!last && last.index >= rows.length - 20;
  useEffect(() => {
    if (nearEnd && q.hasNextPage && !q.isFetchingNextPage) q.fetchNextPage();
  }, [nearEnd, q]);

  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const padTop = items[0]?.start ?? 0;
  const padBottom = last ? v.getTotalSize() - last.end : 0;
  const desc = sort.startsWith("-");
  const sortKey = sort.replace(/^-/, "");
  const sizes = table.getAllLeafColumns().map((c) => c.getSize());
  const sum = sizes.reduce((a, b) => a + b, 0);
  const busy = q.isPending || q.isPlaceholderData;
  const empty = q.isSuccess && rows.length === 0;
  const filtered = !!props.onClear;
  return (
    <div className="pt">
      {/* Always one line tall, so the table does not jump when a filter turns on: "N match" then, else the page's note. */}
      <p className="note pt-count" aria-live="polite">
        {q.isPending ? `Loading ${label}…` : filtered || !props.note ? <>{num(total)} {label}{filtered ? " match" : ""}{filtered && props.note && <span className="muted"> · {props.note}</span>}</> : props.note}
        {q.isPlaceholderData && <span className="pt-upd">updating…</span>}
      </p>
      <div ref={box} className={`scroll pt-box${q.isPlaceholderData ? " pt-busy" : ""}`} style={empty ? { height: "auto" } : props.height != null ? { height: props.height } : { height: `calc(100dvh - ${top}px - 16px)`, minHeight: 360 }} tabIndex={0} aria-label={`${label} table`} aria-busy={busy} onScroll={onScroll}>
        <table className="fixed" style={{ minWidth: props.fit ? Math.round(sum * 0.75) : sum }}>
          <colgroup>{sizes.map((w, i) => <col key={i} style={{ width: `${(100 * w) / sum}%` }} />)}</colgroup>
          <thead>
            {table.getHeaderGroups().map((hg) => (
              <tr key={hg.id}>
                {hg.headers.map((h) => {
                  const raw = sortable[h.column.id];
                  const key = raw?.replace(/^-/, "");
                  const descFirst = raw?.startsWith("-");
                  const active = key && sortKey === key;
                  const meta = h.column.columnDef.meta as { num?: boolean } | undefined;
                  return (
                    <th key={h.id} className={meta?.num ? "n" : undefined} aria-sort={active ? (desc ? "descending" : "ascending") : undefined}>
                      {key ? (
                        <button type="button" className={active ? "on" : undefined} title={`Sort by ${String(h.column.columnDef.header)}`}
                          onClick={() => onSort(active ? (desc ? key : `-${key}`) : descFirst ? `-${key}` : key)}>
                          {flexRender(h.column.columnDef.header, h.getContext())}<span className="sortmark" aria-hidden="true">{active ? (desc ? "↓" : "↑") : "↕"}</span>
                        </button>
                      ) : (
                        flexRender(h.column.columnDef.header, h.getContext())
                      )}
                    </th>
                  );
                })}
              </tr>
            ))}
          </thead>
          <tbody>
            {q.isPending && Array.from({ length: 8 }, (_, i) => (
              <tr key={`sk${i}`} className="pt-sk" aria-hidden="true" style={{ height: rowHeight }}>
                {sizes.map((_, j) => <td key={j}><span className="skel" style={{ width: `${[70, 45, 60, 35, 55][(i + j) % 5]}%` }} /></td>)}
              </tr>
            ))}
            {padTop > 0 && <tr style={{ height: padTop }} aria-hidden="true" />}
            {items.map((vi) => {
              const row = table.getRowModel().rows[vi.index];
              return (
                <tr key={row.id} data-index={vi.index} ref={v.measureElement}>
                  {row.getVisibleCells().map((c) => {
                    const meta = c.column.columnDef.meta as { num?: boolean } | undefined;
                    return (
                      <td key={c.id} className={meta?.num ? "n" : undefined}>
                        {flexRender(c.column.columnDef.cell, c.getContext())}
                      </td>
                    );
                  })}
                </tr>
              );
            })}
            {padBottom > 0 && <tr style={{ height: padBottom }} aria-hidden="true" />}
            {q.hasNextPage && rows.length > 0 && (
              <tr className={`pt-sk pt-more${q.isFetchingNextPage ? " busy" : ""}`} aria-hidden="true" style={{ height: rowHeight }}>
                {sizes.map((_, j) => <td key={j}><span className="skel" style={{ width: `${[60, 40, 50][j % 3]}%` }} /></td>)}
              </tr>
            )}
          </tbody>
        </table>
        {empty && (
          <div className="empty pt-empty">
            No {label} match.{props.onClear && <> <button type="button" className="linkish" onClick={props.onClear}>Clear filters</button></>}
          </div>
        )}
      </div>
    </div>
  );
}
