import type { ReactNode } from "react";
import type { AIGuard } from "../api";

const TIP = "Not found in the data SANset gave the model: check it before you use it.";

/** text with every word the guard could not find in the data marked. */
export function Marked({ text, guard }: { text: string; guard?: AIGuard }): ReactNode {
  const items = (guard?.Unsupported ?? []).map((u) => u.Text).filter(Boolean);
  if (!items.length) return text;
  const esc = items.map((s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).sort((a, b) => b.length - a.length);
  const re = new RegExp(`(${esc.join("|")})`, "gi");
  return text.split(re).map((part, i) => (i % 2 ? <mark key={i} className="guard-miss" title={TIP}>{part}</mark> : part));
}

/** One short line under a model's text: what the guard did not find. */
export function GuardNote({ guard }: { guard?: AIGuard }) {
  const n = guard?.Unsupported?.length ?? 0;
  if (!n) return null;
  const what = (guard?.Unsupported ?? []).map((u) => u.Text).join(", ");
  return (
    <p className="guard-note" role="note" title={TIP}>
      <span aria-hidden>⚠</span> {n === 1 ? "1 value" : `${n} values`} not found in the data: {what}
    </p>
  );
}
