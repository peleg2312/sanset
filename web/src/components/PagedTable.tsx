import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type MouseEvent, type ReactElement, type ReactNode, type RefObject } from "react";
import { shortNote } from "../notefold";
import { useNavigate } from "react-router-dom";
import { keepPreviousData, useInfiniteQuery, useQueries } from "@tanstack/react-query";
import { elementScroll, useVirtualizer } from "@tanstack/react-virtual";
import { flexRender, getCoreRowModel, useReactTable, type ColumnDef, type Row } from "@tanstack/react-table";
import { wantNextPage } from "../paging";
import { api, errorText, num, type Page, type VMStat } from "../api";
import { Failed } from "./Status";
import { SortMark } from "./SortTh";
import { appPath } from "../base";
import { loadStats, statRefKey, type RowStat, type StatRef } from "./Stats";
import "../pages/storage.css";

const PAGE = 100;

// Scroll position per query key, so Back returns to the same row. Module-level: it outlives the page.
const scrollAt = new Map<string, number>();

// At least 1280 px wide: pages show their optional columns (read latency, 24 h line, vCenter) only then,
// so a 1180 px laptop gets no sideways scroll.
// A page whose full column set is wider (the VM list: 10 columns, ~1,110 px) asks for more.
const mqs = new Map<number, MediaQueryList>();
const mq = (px: number) => mqs.get(px) ?? mqs.set(px, window.matchMedia(`(min-width: ${px}px)`)).get(px)!;
export const useWide = (px = 1280) => useSyncExternalStore((cb) => { const m = mq(px); m.addEventListener("change", cb); return () => m.removeEventListener("change", cb); }, () => mq(px).matches);

// The virtualizer's box size, from a ResizeObserver only (see useVirtualizer below).
function observeBox(inst: { scrollElement: Element | null }, cb: (r: { width: number; height: number }) => void) {
  const el = inst.scrollElement;
  if (!el) return;
  const ro = new ResizeObserver(([e]) => {
    const b = e.borderBoxSize?.[0];
    cb(b ? { width: Math.round(b.inlineSize), height: Math.round(b.blockSize) } : { width: Math.round(e.contentRect.width), height: Math.round(e.contentRect.height) });
  });
  ro.observe(el);
  return () => ro.disconnect();
}

const rowHs = new Map<string, number>();
const lastTop = new Map<string, number>();
/**
 * The element's top in the page, kept current, so a scroll box can run to the bottom of the viewport:
 * height calc(100dvh - top - 16px). Content above (KPIs, causes) can load later and push it down.
 */
export function useFillTop(el: RefObject<HTMLElement | null>, on = true) {
  // First guess: where it was last time on this page, so the first frame already has about the right height.
  const [top, setTop] = useState(() => lastTop.get(location.pathname) ?? 0);
  useLayoutEffect(() => {
    if (!on) return;
    const measure = () => {
      if (!el.current) return;
      const t = Math.round(el.current.getBoundingClientRect().top + window.scrollY);
      lastTop.set(location.pathname, t);
      setTop(t);
    };
    // No measure here: a read in a layout effect forces a layout mid-commit (~70 ms at 6x CPU on the VM
    // list). The observer's first call comes after the browser's own layout and before paint: same frame,
    // no forced layout.
    window.addEventListener("resize", measure);
    const ro = new ResizeObserver(measure);
    ro.observe(document.body);
    return () => { window.removeEventListener("resize", measure); ro.disconnect(); };
  }, [on, el]);
  return top;
}

/** A cell's row numbers (latency, IOPS, 24 h line), fetched by PagedTable once per page: see the `stats` prop. */
export const rowStat = (c: object): RowStat => (c as { stat?: RowStat }).stat;

// num: right-aligned numbers; title: what the column means, shown on its header.
type Meta = { num?: boolean; title?: string } | undefined;

// "1 VM matches", "2 VMs match": the label is plural; one row drops its last "s".
const countText = (n: number, label: string) => `${num(n)} ${n === 1 ? label.replace(/s$/, "") : label}`;

// A cell cut with an ellipsis gets its full text as a tooltip, on first hover only (a read of its width
// per row as rows scroll in would force layouts; one read on hover costs nothing).
function titleCut(e: MouseEvent<HTMLTableSectionElement>) {
  for (let el = e.target as HTMLElement | null; el && el.tagName !== "TBODY"; el = el.parentElement) {
    if (el.title) return;
    if (el.scrollWidth > el.clientWidth + 1) {
      const t = el.textContent?.trim();
      if (t) el.title = t;
      return;
    }
    if (el.tagName === "TD") return;
  }
}

// One table row. Memoised: scrolling re-renders the table, but a row already drawn is left alone unless
// its data or its numbers change. Links in cells are plain <a href>: the table body navigates for them.
const BodyRow = memo(function BodyRow<T>({ row, index, stat, height, measure }: { row: Row<T>; index: number; stat: RowStat; height?: number; measure?: (el: Element | null) => void }) {
  return (
    <tr data-index={index} ref={measure} style={height ? { height } : undefined}>
      {row.getVisibleCells().map((c) => {
        const meta = c.column.columnDef.meta as Meta;
        const ctx = stat === undefined ? c.getContext() : { ...c.getContext(), stat };
        return (
          <td key={c.id} className={meta?.num ? "n" : undefined}>
            {flexRender(c.column.columnDef.cell, ctx)}
          </td>
        );
      })}
    </tr>
  );
}) as <T>(p: { row: Row<T>; index: number; stat: RowStat; height?: number; measure?: (el: Element | null) => void }) => ReactElement;

// A page's stats are cached by what the page holds (its rows' refs, hashed once per page), not by its
// place in the list: a refetch that reorders rows never shows one row's numbers on another, and rows
// kept on screen while a new sort loads keep their numbers.
const pageSig = new WeakMap<object, string>();
function sigOf<T>(rows: T[], ref: (r: T) => StatRef | null): string {
  let s = pageSig.get(rows);
  if (s === undefined) {
    let h = 0x811c9dc5;
    const all = rows.map((r) => { const x = ref(r); return x ? statRefKey(x) : ""; }).join("\n");
    for (let i = 0; i < all.length; i++) h = Math.imul(h ^ all.charCodeAt(i), 0x01000193);
    s = `${rows.length}:${(h >>> 0).toString(36)}:${all.length}`;
    pageSig.set(rows, s);
  }
  return s;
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
  // Every row is as tall as the first (cells end in an ellipsis): the first row is measured once and the
  // rest take its height, instead of a forced layout per row as it scrolls in.
  uniform?: boolean;
  // A row's numbers (kind and name for /api/vmstats and the like): fetched once per page of rows while
  // that page is in view, and handed to the cells as `stat` (read it with rowStat(c)).
  stats?: (row: T) => StatRef | null;
  // What to say when nothing matched (why, and what to try). Default: "No <label> match." and Clear filters.
  empty?: ReactNode;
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
  // Uniform rows: the first drawn row's height, measured once.
  // Kept per table (by label) across mounts: Back draws at the measured height at once, so the restored
  // offset lands on the same row.
  const [rowH, setRowHState] = useState(() => rowHs.get(label) ?? 0);
  const setRowH = (h: number) => { rowHs.set(label, h); setRowHState(h); };
  const size = props.uniform && rowH ? rowH : rowHeight;
  // Where the box is scrolled to, as last seen or set: writing scrollTop forces a layout, so it is written
  // only when it changes anything (the virtualizer's mount-time scroll of a fresh table to 0 is skipped).
  const pos = useRef(0);
  // The virtualizer gets its scroll box only after the first paint: on attach it reads the box's scroll
  // height, which in the mount commit forced a full layout of the page (~60-90 ms at 6x CPU). Until then
  // it draws the rows that fit initialRect, from initialOffset, as it would anyway.
  const [live, setLive] = useState(false);
  useEffect(() => setLive(true), []);
  const v = useVirtualizer({
    count: rows.length,
    getScrollElement: () => (live ? box.current : null),
    estimateSize: () => size,
    // A few rows past each edge: enough for a smooth wheel scroll, few enough that a page draws fast.
    overscan: 4,
    // The box's size from a ResizeObserver only: the stock observer also reads it at once, in a layout
    // effect, which forced a full layout mid-commit (~50-70 ms at 6x CPU). Until the observer's first call
    // (after the browser's layout, before paint) the box is taken to fill the viewport below its top.
    initialRect: { width: 0, height: props.height ?? Math.max(360, window.innerHeight - (top || 240) - 16) },
    observeElementRect: observeBox,
    scrollToFn: (offset, o, inst) => {
      const to = offset + (o.adjustments ?? 0);
      if (to === pos.current && o.behavior !== "smooth") return;
      pos.current = to;
      elementScroll(offset, o, inst);
    },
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
      if (pos.current !== 0) box.current.scrollTop = pos.current = 0;
      return;
    }
    if (q.isSuccess && drawn) {
      if (pos.current !== r.to) box.current.scrollTop = pos.current = r.to;
      r.to = -1;
    }
  }, [key, q.isPlaceholderData, q.isSuccess, drawn]);
  const onScroll = () => {
    if (!box.current) return;
    pos.current = box.current.scrollTop;
    // The header's hairline shadow shows once rows pass under it. An attribute React does not own, so a
    // re-render (busy, data) never resets it and scrolling never re-renders.
    const sc = pos.current > 0;
    if (box.current.hasAttribute("data-scrolled") !== sc) box.current.toggleAttribute("data-scrolled", sc);
    if (restore.current?.to === -1) scrollAt.set(key, pos.current);
  };
  // Measured by a ResizeObserver: its first call comes after the browser's own layout, so the read
  // forces none (a getBoundingClientRect here cost a full layout in the middle of the commit).
  const firstRow = useRef<Element | null>(null);
  const setFirst = useRef((el: Element | null) => { if (el) firstRow.current = el; }).current;
  useEffect(() => {
    const tr = firstRow.current;
    if (!props.uniform || rowH || !tr) return;
    const ro = new ResizeObserver((es) => {
      const h = Math.round(es[0].borderBoxSize?.[0]?.blockSize ?? (es[0].target as HTMLElement).offsetHeight);
      if (h > 0) setRowH(h);
    });
    ro.observe(tr);
    return () => ro.disconnect();
  });
  useEffect(() => {
    if (rowH) v.measure();
  }, [rowH, v]);
  const last = items[items.length - 1];
  // Row numbers, one call per page of rows in view (pages already fetched stay cached for a minute).
  const statOf = props.stats;
  const pages = q.data?.pages ?? [];
  const firstPage = items.length ? Math.floor(items[0].index / PAGE) : 0;
  const lastPage = last ? Math.floor(last.index / PAGE) : 0;
  const pageStats = useQueries({
    queries: pages.map((p, i) => ({
      queryKey: ["rowstats", statOf ? sigOf(p.Rows, statOf) : ""],
      queryFn: ({ signal }: { signal: AbortSignal }) => loadStats(p.Rows.map((r) => statOf!(r)), signal),
      enabled: !!statOf && i >= firstPage && i <= lastPage,
      staleTime: 60_000,
      retry: false,
    })),
  });
  const statFor = (i: number): RowStat => {
    if (!statOf) return undefined;
    const ps = pageStats[Math.floor(i / PAGE)];
    if (!ps || (ps.isPending && !ps.isError)) return undefined;
    if (ps.isError) return null;
    const ref = statOf(rows[i]);
    return ref ? ((ps.data as Record<string, VMStat> | undefined)?.[statRefKey(ref)] ?? null) : null;
  };
  // Links in cells are plain anchors (a router Link per cell costs a hook set each); one handler routes them.
  const navigate = useNavigate();
  const onClick = (e: MouseEvent<HTMLTableSectionElement>) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const a = (e.target as Element).closest?.("a[href]") as HTMLAnchorElement | null;
    const to = a && !a.target && !a.hasAttribute("download") ? appPath(a) : null;
    if (to == null) return;
    e.preventDefault();
    navigate(to);
  };
  const nearEnd = !!last && last.index >= rows.length - 20;
  useEffect(() => {
    if (wantNextPage(nearEnd, q)) q.fetchNextPage();
  }, [nearEnd, q]);

  // Only when there is nothing to show: a later page or a refresh that fails keeps the rows already loaded.
  if (q.isError && !q.data) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const padTop = items[0]?.start ?? 0;
  const padBottom = last ? v.getTotalSize() - last.end : 0;
  const desc = sort.startsWith("-");
  const sortKey = sort.replace(/^-/, "");
  const modelRows = table.getRowModel().rows;
  const sizes = table.getAllLeafColumns().map((c) => c.getSize());
  const sum = sizes.reduce((a, b) => a + b, 0);
  const busy = q.isPending || q.isPlaceholderData;
  const empty = q.isSuccess && rows.length === 0;
  const filtered = !!props.onClear;
  return (
    <div className="pt">
      {/* Always one line tall, so the table does not jump when a filter turns on: "N match" then, else the page's note. */}
      <p className="note pt-count" aria-live="polite">
        {q.isPending ? `Loading ${label}…` : filtered || !props.note ? <>{filtered ? countText(total, label) : `${num(total)} ${label}`}{filtered ? (total === 1 ? " matches" : " match") : ""}{filtered && props.note && <span className="muted"> · {props.note}</span>}</> : props.note}
        {q.isPlaceholderData && <span className="pt-upd">updating…</span>}
        {q.isRefetchError && <span className="warn"> · not refreshed: {errorText(q.error)}</span>}
        {q.data?.pages[0]?.Note && <span className="warn" title={shortNote(q.data.pages[0].Note).title}> · {shortNote(q.data.pages[0].Note, 100).text}</span>}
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
                  const meta = h.column.columnDef.meta as Meta;
                  const hd = h.column.columnDef.header;
                  const name = typeof hd === "string" ? hd : "this column";
                  return (
                    <th key={h.id} className={meta?.num ? "n" : undefined} title={key ? undefined : meta?.title} aria-sort={active ? (desc ? "descending" : "ascending") : undefined}>
                      {key ? (
                        <button type="button" className={active ? "on" : undefined} title={meta?.title ? `${meta.title}. Click to sort.` : `Sort by ${name}`}
                          onClick={() => onSort(active ? (desc ? key : `-${key}`) : descFirst ? `-${key}` : key)}>
                          {flexRender(h.column.columnDef.header, h.getContext())}<SortMark on={!!active} desc={desc} />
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
          <tbody onClick={onClick} onMouseOver={titleCut}>
            {q.isPending && Array.from({ length: 8 }, (_, i) => (
              <tr key={`sk${i}`} className="pt-sk" aria-hidden="true" style={{ height: rowHeight }}>
                {sizes.map((_, j) => <td key={j}><span className="skel" style={{ width: `${[70, 45, 60, 35, 55][(i + j) % 5]}%` }} /></td>)}
              </tr>
            ))}
            {padTop > 0 && <tr style={{ height: padTop }} aria-hidden="true" />}
            {items.map((vi) => {
              const row = modelRows[vi.index];
              return <BodyRow<T> key={row.id} row={row} index={vi.index} stat={statFor(vi.index)} height={props.uniform && rowH ? rowH : undefined} measure={props.uniform ? (vi.index === items[0].index ? setFirst : undefined) : v.measureElement} />;
            })}
            {padBottom > 0 && <tr style={{ height: padBottom }} aria-hidden="true" />}
            {q.isFetchNextPageError && rows.length > 0 && (
              <tr className="pt-more-err">
                <td colSpan={sizes.length}><Failed error={q.error} onRetry={() => void q.fetchNextPage()} /></td>
              </tr>
            )}
            {q.hasNextPage && rows.length > 0 && !q.isFetchNextPageError && (
              <tr className={`pt-sk pt-more${q.isFetchingNextPage ? " busy" : ""}`} aria-hidden="true" style={{ height: rowHeight }}>
                {sizes.map((_, j) => <td key={j}><span className="skel" style={{ width: `${[60, 40, 50][j % 3]}%` }} /></td>)}
              </tr>
            )}
          </tbody>
        </table>
        {empty && (
          <div className="empty pt-empty">
            <EmptyIcon />
            <span>{props.empty ?? <>No {label} match.{props.onClear && <> <button type="button" className="linkish" onClick={props.onClear}>Clear filters</button></>}</>}</span>
          </div>
        )}
      </div>
    </div>
  );
}

/** The small calm mark in front of an empty list's line: a magnifier over an empty row. */
export function EmptyIcon() {
  return (
    <svg className="empty-ic" width="28" height="28" viewBox="0 0 28 28" aria-hidden="true">
      <rect x="2.5" y="6.5" width="17" height="4" rx="2" fill="none" stroke="currentColor" strokeWidth="1.4" opacity=".45" />
      <rect x="2.5" y="14.5" width="11" height="4" rx="2" fill="none" stroke="currentColor" strokeWidth="1.4" opacity=".3" />
      <circle cx="19" cy="17" r="5" fill="none" stroke="currentColor" strokeWidth="1.6" />
      <path d="m22.6 20.6 3 3" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
    </svg>
  );
}
