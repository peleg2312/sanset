// Severity marker: a shape plus a word, so it reads without colour.
const Tri = () => (
  <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 1l7.5 13.5H.5z" fill="currentColor" /><path d="M8 6v3.5M8 11.8v.4" stroke="#fff" strokeWidth="1.8" strokeLinecap="round" /></svg>
);
const Dia = () => (
  <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 .8l7.2 7.2L8 15.2.8 8z" fill="currentColor" /><path d="M8 4.8v3.6M8 10.8v.4" stroke="#fff" strokeWidth="1.8" strokeLinecap="round" /></svg>
);
/** compact: shape only (triangle = critical, diamond = warning); the word stays for screen readers and the tooltip. */
export function Sev({ s, compact = false }: { s: "crit" | "warn"; compact?: boolean }) {
  const word = s === "crit" ? "Critical" : "Warning";
  return (
    <span className={`sv ${s}`} title={compact ? word : undefined}>
      {s === "crit" ? <Tri /> : <Dia />}
      {compact ? <span className="sr">{word}</span> : word}
    </span>
  );
}

/** Status of a whole layer or page (Home cards, the verdict): the Sev shapes for crit and warn, a ticked circle for
 * normal, a hollow ring while not measured. Shape only; the word is the caller's (sr-only text or a tooltip).
 * Colour comes from CSS (.stm.crit/.warn/.ok/.none), so the dark theme twins it. */
export function StatusMark({ s, size = 14 }: { s: "crit" | "warn" | "ok" | "none"; size?: number }) {
  return (
    <span className={`stm ${s}`} aria-hidden="true">
      {s === "crit" ? (
        <svg width={size} height={size} viewBox="0 0 16 16"><path d="M8 1l7.5 13.5H.5z" fill="currentColor" /><path d="M8 6v3.5M8 11.8v.4" stroke="#fff" strokeWidth="1.8" strokeLinecap="round" /></svg>
      ) : s === "warn" ? (
        <svg width={size} height={size} viewBox="0 0 16 16"><path d="M8 .8l7.2 7.2L8 15.2.8 8z" fill="currentColor" /><path d="M8 4.8v3.6M8 10.8v.4" stroke="#fff" strokeWidth="1.8" strokeLinecap="round" /></svg>
      ) : s === "ok" ? (
        <svg width={size} height={size} viewBox="0 0 16 16"><circle cx="8" cy="8" r="7" fill="currentColor" /><path d="M4.9 8.3l2.1 2.1 4.1-4.4" fill="none" stroke="#fff" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" /></svg>
      ) : (
        <svg width={size} height={size} viewBox="0 0 16 16"><circle cx="8" cy="8" r="5.8" fill="none" stroke="currentColor" strokeWidth="2" /></svg>
      )}
    </span>
  );
}
