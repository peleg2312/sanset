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
