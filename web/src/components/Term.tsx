import { useId, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { glossary, splitTerms } from "../glossary";

/**
 * A jargon word with its plain meaning on hover or keyboard focus (dotted underline).
 * The tip renders into <body>: page sections have overflow and transforms that would clip a fixed tip.
 */
export function Term({ k, children }: { k: string; children?: ReactNode }) {
  const e = glossary[k];
  const id = useId();
  const ref = useRef<HTMLSpanElement>(null);
  const [at, setAt] = useState<{ x: number; y: number; up: boolean } | null>(null);
  if (!e) return <>{children}</>;
  const show = () => {
    const r = ref.current?.getBoundingClientRect();
    if (!r) return;
    const up = r.bottom + 120 > window.innerHeight;
    setAt({ x: Math.max(12, Math.min(r.left, window.innerWidth - 312)), y: up ? r.top - 6 : r.bottom + 6, up });
  };
  const hide = () => setAt(null);
  return (
    <>
      <span ref={ref} className="term" tabIndex={0} aria-describedby={at ? id : undefined}
        onMouseEnter={show} onMouseLeave={hide} onFocus={show} onBlur={hide} onKeyDown={(ev) => { if (ev.key === "Escape") hide(); }}>
        {children ?? e.term}
      </span>
      {at && createPortal(
        <span id={id} role="tooltip" className={`term-tip${at.up ? " up" : ""}`} style={{ left: at.x, top: at.y }}>
          <b>{e.term}</b> {e.text}
        </span>,
        document.body,
      )}
    </>
  );
}

/** Running text with its SAN words explained: each known word, the first time it appears, gets a <Term>. */
export function Plain({ text }: { text: string }) {
  return <>{splitTerms(text).map((p, i) => (typeof p === "string" ? p : <Term key={i} k={p.k}>{p.text}</Term>))}</>;
}
