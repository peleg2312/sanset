// One small popover for the top bar (site picker, theme, user menu): a button and a panel under it.
// The panel follows the theme (polish/topbar.css .hpop-panel), opens with a short scale/fade, and closes on
// Esc, a click outside, Tab out, or a pick. Arrow keys, Home and End move between its items ([data-item]);
// focus goes to the picked item on open and back to the button on close.
import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";

export function HeaderPop({ id, label, title, className, button, role = "menu", children }: {
  id: string;
  /** Accessible name of the button (and of the panel). */
  label: string;
  title?: string;
  className?: string;
  button: ReactNode;
  role?: "menu" | "listbox" | "dialog";
  children: (close: (focusButton?: boolean) => void) => ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const wrap = useRef<HTMLSpanElement>(null), btn = useRef<HTMLButtonElement>(null), panel = useRef<HTMLDivElement>(null);
  const pid = useId();
  const close = (focusButton = true) => {
    setOpen(false);
    if (focusButton) btn.current?.focus();
  };
  useEffect(() => {
    if (!open) return;
    const down = (e: MouseEvent) => { if (!wrap.current?.contains(e.target as Node)) setOpen(false); };
    document.addEventListener("mousedown", down);
    // Focus the picked item (or the first) once the panel is there.
    const items = panel.current?.querySelectorAll<HTMLElement>("[data-item]");
    const picked = panel.current?.querySelector<HTMLElement>('[data-item][aria-selected="true"], [data-item][aria-checked="true"]');
    (picked ?? items?.[0])?.focus();
    return () => document.removeEventListener("mousedown", down);
  }, [open]);
  const keys = (e: KeyboardEvent) => {
    const items = Array.from(panel.current?.querySelectorAll<HTMLElement>("[data-item]") ?? []);
    const i = items.indexOf(document.activeElement as HTMLElement);
    const go = (n: number) => { e.preventDefault(); items[(n + items.length) % items.length]?.focus(); };
    if (e.key === "Escape") { e.preventDefault(); close(); }
    else if (e.key === "Tab") setOpen(false);
    else if (e.key === "ArrowDown") go(i + 1);
    else if (e.key === "ArrowUp") go(i < 0 ? items.length - 1 : i - 1);
    else if (e.key === "Home") go(0);
    else if (e.key === "End") go(items.length - 1);
    else if (e.key.length === 1 && /\S/.test(e.key)) {
      // Type-ahead: the next item starting with the letter.
      const k = e.key.toLowerCase();
      const n = items.findIndex((el, j) => j > i && (el.dataset.item ?? "").toLowerCase().startsWith(k));
      const m = n >= 0 ? n : items.findIndex((el) => (el.dataset.item ?? "").toLowerCase().startsWith(k));
      if (m >= 0) go(m);
    }
  };
  return (
    <span ref={wrap} className={`hpop${open ? " open" : ""}${className ? ` ${className}` : ""}`}>
      <button
        ref={btn}
        type="button"
        className="hb"
        data-pop={id}
        aria-label={label}
        title={open ? undefined : title ?? label}
        aria-haspopup={role === "dialog" ? "dialog" : role}
        aria-expanded={open}
        aria-controls={open ? pid : undefined}
        onClick={() => setOpen((o) => !o)}
        onKeyDown={(e) => { if (e.key === "ArrowDown" && !open) { e.preventDefault(); setOpen(true); } }}
      >
        {button}
      </button>
      {open && (
        <div ref={panel} id={pid} className="hpop-panel" role={role} aria-label={label} onKeyDown={keys}>
          {children(close)}
        </div>
      )}
    </span>
  );
}

/** A check mark for the picked row (hidden on the others, so rows line up). */
export function Check({ on }: { on: boolean }) {
  return (
    <svg className={`hpop-check${on ? " on" : ""}`} viewBox="0 0 16 16" aria-hidden="true"><path d="M3.5 8.5l3 3 6-7" /></svg>
  );
}
