import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { num } from "../format";

export type Opt = { value: string; label: string; count?: number; hint?: string };

/**
 * A dropdown that looks the same on every browser: a button that shows the chosen option and a
 * popup list under it (above it near the bottom of the window). Same shape as a native select:
 * `value`, `onChange(value)`, `options`. Keyboard: arrows, Home/End, Enter, Escape, type-ahead;
 * with more than 8 options the popup has a search box. `label` is the accessible name; `prefix`
 * shows it inside the button too ("Array: All").
 */
export function Select({ value, onChange, options, label, prefix, size, className, disabled, title, search, width }: {
  value: string;
  onChange: (v: string) => void;
  options: Opt[];
  label: string;
  prefix?: string;
  size?: "sm" | "xs";
  className?: string;
  disabled?: boolean;
  title?: string;
  search?: boolean;
  width?: number;
}) {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [act, setAct] = useState(0);
  const [pos, setPos] = useState<{ left: number; top?: number; bottom?: number; minWidth: number; maxHeight: number } | null>(null);
  const btn = useRef<HTMLButtonElement>(null);
  const pop = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const typed = useRef({ s: "", t: 0 });
  const id = useId();
  const withSearch = search ?? options.length > 8;
  const cur = options.find((o) => o.value === value);
  const shown = useMemo(() => {
    const t = text.trim().toLowerCase();
    return t ? options.filter((o) => o.label.toLowerCase().includes(t) || o.value.toLowerCase().includes(t)) : options;
  }, [options, text]);

  const place = () => {
    const b = btn.current?.getBoundingClientRect();
    if (!b) return;
    const below = window.innerHeight - b.bottom - 8;
    const above = b.top - 8;
    const want = Math.min(360, options.length * 36 + (withSearch ? 52 : 12));
    const up = below < Math.min(want, 220) && above > below;
    const left = Math.max(8, Math.min(b.left, window.innerWidth - Math.max(b.width, 200) - 8));
    setPos(up
      ? { left, bottom: window.innerHeight - b.top + 4, minWidth: b.width, maxHeight: Math.min(360, above) }
      : { left, top: b.bottom + 4, minWidth: b.width, maxHeight: Math.min(360, below) });
  };
  const show = () => {
    if (disabled) return;
    setText("");
    setAct(Math.max(0, options.findIndex((o) => o.value === value)));
    place();
    setOpen(true);
  };
  const close = (focus = true) => {
    setOpen(false);
    if (focus) btn.current?.focus();
  };
  const pick = (o: Opt | undefined) => {
    if (!o) return;
    close();
    if (o.value !== value) onChange(o.value);
  };

  useLayoutEffect(() => {
    if (!open) return;
    (withSearch ? pop.current?.querySelector("input") : list.current)?.focus({ preventScroll: true });
  }, [open, withSearch]);
  // Outside click closes; scrolling or resizing the page moves the popup with its button.
  useEffect(() => {
    if (!open) return;
    const down = (e: PointerEvent) => {
      const t = e.target as Node;
      if (!pop.current?.contains(t) && !btn.current?.contains(t)) close(false);
    };
    const move = (e: Event) => { if (!pop.current?.contains(e.target as Node)) place(); };
    document.addEventListener("pointerdown", down, true);
    window.addEventListener("scroll", move, true);
    window.addEventListener("resize", move);
    return () => {
      document.removeEventListener("pointerdown", down, true);
      window.removeEventListener("scroll", move, true);
      window.removeEventListener("resize", move);
    };
  });
  // Keep the active row in view.
  useEffect(() => {
    if (open) list.current?.querySelector<HTMLElement>(`[data-i="${act}"]`)?.scrollIntoView({ block: "nearest" });
  }, [act, open]);

  const onBtnKey = (e: KeyboardEvent) => {
    if (["ArrowDown", "ArrowUp", "Enter", " "].includes(e.key)) {
      e.preventDefault();
      show();
    }
  };
  const onKey = (e: KeyboardEvent) => {
    const n = shown.length;
    if (e.key === "ArrowDown") { e.preventDefault(); setAct((a) => Math.min(n - 1, a + 1)); }
    else if (e.key === "ArrowUp") { e.preventDefault(); setAct((a) => Math.max(0, a - 1)); }
    else if (e.key === "Home" && !withSearch) { e.preventDefault(); setAct(0); }
    else if (e.key === "End" && !withSearch) { e.preventDefault(); setAct(n - 1); }
    else if (e.key === "PageDown") { e.preventDefault(); setAct((a) => Math.min(n - 1, a + 8)); }
    else if (e.key === "PageUp") { e.preventDefault(); setAct((a) => Math.max(0, a - 8)); }
    else if (e.key === "Enter") { e.preventDefault(); pick(shown[act]); }
    else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); close(); }
    else if (e.key === "Tab") close(false);
    else if (!withSearch && e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
      // Type-ahead: the first option that starts with what was typed in the last 0.7 s.
      const now = Date.now();
      typed.current = { s: (now - typed.current.t < 700 ? typed.current.s : "") + e.key.toLowerCase(), t: now };
      const i = shown.findIndex((o) => o.label.toLowerCase().startsWith(typed.current.s));
      if (i >= 0) setAct(i);
    }
  };

  const cls = ["ss-sel", size, open ? "open" : "", className].filter(Boolean).join(" ");
  // A filter (its first option is "All …" or "Any …"): unset it shows just its name ("Array ⌄"), set it is tinted.
  const filter = !!prefix && options[0]?.value === "" && /^(All|Any)\b/.test(options[0].label);
  return (
    <>
      <button ref={btn} type="button" className={cls} disabled={disabled} title={title} style={width ? { width } : undefined}
        data-all={filter && value === "" ? "" : undefined} data-on={filter && value !== "" ? "" : undefined}
        aria-haspopup="listbox" aria-expanded={open} aria-label={`${label}: ${cur?.label ?? (value || "none")}`} aria-controls={open ? `${id}-l` : undefined}
        onClick={() => (open ? close() : show())} onKeyDown={onBtnKey}>
        {prefix && <span className="ss-pre">{prefix}</span>}
        <span className="ss-val">{cur?.label ?? (value || "–")}</span>
        <svg className="ss-chev" width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><path d="M3 4.5 6 7.5 9 4.5" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" /></svg>
      </button>
      {open && pos && createPortal(
        <div ref={pop} className={`ss-pop${pos.bottom != null ? " up" : ""}`} style={{ left: pos.left, top: pos.top, bottom: pos.bottom, minWidth: Math.max(pos.minWidth, 180), maxHeight: pos.maxHeight }} onKeyDown={onKey}>
          {withSearch && (
            <div className="ss-find">
              <input className="inp search sm" type="search" autoComplete="off" spellCheck={false} placeholder={`Find ${/^[A-Z][a-z]/.test(label) ? label[0].toLowerCase() + label.slice(1) : label}`} aria-label={`Find ${label}`}
                aria-controls={`${id}-l`} aria-activedescendant={shown[act] ? `${id}-${act}` : undefined}
                value={text} onChange={(e) => { setText(e.target.value); setAct(0); }} />
            </div>
          )}
          <ul ref={list} id={`${id}-l`} role="listbox" aria-label={label} tabIndex={-1} aria-activedescendant={!withSearch && shown[act] ? `${id}-${act}` : undefined}>
            {shown.map((o, i) => (
              <li key={o.value} id={`${id}-${i}`} data-i={i} role="option" aria-selected={o.value === value} className={i === act ? "act" : undefined}
                onPointerMove={() => i !== act && setAct(i)} onClick={() => pick(o)}>
                <svg className="ss-tick" width="14" height="14" viewBox="0 0 14 14" aria-hidden="true"><path d="M3 7.2 5.8 10 11 4" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" /></svg>
                <span className="ss-lab">{o.label}{o.hint && <small>{o.hint}</small>}</span>
                {o.count != null && <span className="ss-n">{num(o.count)}</span>}
              </li>
            ))}
            {!shown.length && <li className="ss-none" role="presentation">No match</li>}
          </ul>
        </div>,
        document.body,
      )}
    </>
  );
}

/** Options with counts from rows: one per distinct key, most rows first; `all` adds the "All …" option on top. */
export function optsFrom<T>(rows: readonly T[], key: (r: T) => string | undefined, label: (k: string) => string = (k) => k, all?: string): Opt[] {
  const m = new Map<string, number>();
  for (const r of rows) {
    const k = key(r);
    if (k) m.set(k, (m.get(k) ?? 0) + 1);
  }
  const out = [...m].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0], undefined, { numeric: true })).map(([k, n]) => ({ value: k, label: label(k), count: n }));
  return all ? [{ value: "", label: all, count: rows.length }, ...out] : out;
}

/** A small visible label over a control, for forms (filter bars use `prefix` instead). */
export function Field({ label, children }: { label: string; children: ReactNode }) {
  return <label className="fl">{label}{children}</label>;
}
