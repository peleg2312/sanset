import { useEffect, useLayoutEffect, useMemo, useRef } from "react";
import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { useVirtualizer } from "@tanstack/react-virtual";
import { flexRender, getCoreRowModel, useReactTable, type ColumnDef } from "@tanstack/react-table";
import { api, num, type Page } from "../api";
import { Failed } from "./Status";
import "../pages/storage.css";

const PAGE = 100;

// Scroll position per query key, so Back returns to the same row. Module-level: it outlives the page.
const scrollAt = new Map<string, number>();

// PagedTable shows a server-paged, server-sorted list with a virtualised
// body: only the visible rows are in the DOM and the next page loads as you
// scroll, so 36k VMs stay fast. Columns take their width from the column's `size`
// (a weight, table-layout fixed) so they do not shift as rows load.
// While the first page loads it shows skeleton rows at the row height; while a new
// sort or filter loads it keeps the old rows, faded, so the table never jumps.
export function PagedTable<T>(props: {
  queryKey: unknown[];
  url: (offset: number, limit: number) => string;
  columns: ColumnDef<T, unknown>[];
  sort: string;
  onSort: (key: string) => void;
  sortable: Record<string, string>; // column id -> server sort key; "-key" sorts descending on the first click (latency, counts)
  label: string;
  height?: number;
  rowHeight?: number; // first guess per row; rows are measured once drawn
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

  if (q.isError) return <Failed error={q.error} />;
  const padTop = items[0]?.start ?? 0;
  const padBottom = last ? v.getTotalSize() - last.end : 0;
  const desc = sort.startsWith("-");
  const sortKey = sort.replace(/^-/, "");
  const sizes = table.getAllLeafColumns().map((c) => c.getSize());
  const sum = sizes.reduce((a, b) => a + b, 0);
  const busy = q.isPending || q.isPlaceholderData;
  return (
    <div className="pt">
      <p className="note pt-count" aria-live="polite">
        {q.isPending ? `Loading ${label}…` : <>{num(total)} {label}{rows.length < total ? <span className="muted">, {num(rows.length)} loaded{q.isFetchingNextPage ? ", loading more…" : ""}</span> : null}</>}
        {q.isPlaceholderData && <span className="pt-upd">updating…</span>}
      </p>
      <div ref={box} className={`scroll pt-box${q.isPlaceholderData ? " pt-busy" : ""}`} style={{ height: props.height ?? 640 }} tabIndex={0} aria-label={`${label} table`} aria-busy={busy} onScroll={onScroll}>
        <table className="fixed" style={{ minWidth: sum }}>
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
          </tbody>
        </table>
        {q.isSuccess && rows.length === 0 && <div className="empty">Nothing matches these filters.</div>}
      </div>
    </div>
  );
}
