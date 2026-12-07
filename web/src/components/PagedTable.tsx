import { useEffect, useMemo, useRef } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useVirtualizer } from "@tanstack/react-virtual";
import { flexRender, getCoreRowModel, useReactTable, type ColumnDef } from "@tanstack/react-table";
import { api, num, type Page } from "../api";
import { Failed } from "./Status";

const PAGE = 100;

// PagedTable shows a server-paged, server-sorted list with a virtualised
// body: only the visible rows are in the DOM and the next page loads as you
// scroll, so 36k VMs stay fast.
export function PagedTable<T>(props: {
  queryKey: unknown[];
  url: (offset: number, limit: number) => string;
  columns: ColumnDef<T, unknown>[];
  sort: string;
  onSort: (key: string) => void;
  sortable: Record<string, string>; // column id -> server sort key; "-key" sorts descending on the first click (latency, counts)
  label: string;
  height?: number;
}) {
  const { queryKey, url, columns, sort, onSort, sortable, label } = props;
  const q = useInfiniteQuery({
    queryKey,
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
  const v = useVirtualizer({ count: rows.length, getScrollElement: () => box.current, estimateSize: () => 41, overscan: 12 });
  const items = v.getVirtualItems();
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
  return (
    <div>
      <p className="note" aria-live="polite" style={{ margin: "0 0 8px" }}>
        {q.isPending ? "Loading…" : `${num(total)} ${label}, ${num(rows.length)} loaded`}
      </p>
      <div ref={box} className="scroll" style={{ height: props.height ?? 640 }} tabIndex={0} aria-label={`${label} table`}>
        <table>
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
            {padTop > 0 && <tr style={{ height: padTop }} aria-hidden="true" />}
            {items.map((vi) => {
              const row = table.getRowModel().rows[vi.index];
              return (
                <tr key={row.id} style={{ height: 41 }}>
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
