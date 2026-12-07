import { useEffect, useRef, useState, type InputHTMLAttributes, type KeyboardEvent } from "react";

/**
 * A filter box whose value lives in the URL. Typing changes only this input; the URL (and with it
 * the page and its table) changes once the typing pauses for `ms`. Writing the URL on every
 * keystroke re-rendered the whole page and table per key (~180 ms a key at 4x CPU on the VM list).
 * A change of `value` from outside (Clear, Back, a tab) shows in the box.
 */
export function FilterInput({ value, onCommit, ms = 250, ...rest }: { value: string; onCommit: (v: string) => void; ms?: number } & Omit<InputHTMLAttributes<HTMLInputElement>, "value" | "onChange">) {
  const [v, setV] = useState(value);
  const [prev, setPrev] = useState(value);
  const sent = useRef(value);
  const commit = useRef(onCommit);
  commit.current = onCommit;
  if (value !== prev) {
    setPrev(value);
    if (value !== sent.current) {
      sent.current = value;
      setV(value);
    }
  }
  useEffect(() => {
    if (v === sent.current) return;
    const t = setTimeout(() => {
      sent.current = v;
      commit.current(v);
    }, ms);
    return () => clearTimeout(t);
  }, [v, ms]);
  // Enter applies the filter at once instead of waiting for the pause; Escape empties it at once.
  const now = (e: KeyboardEvent<HTMLInputElement>) => {
    rest.onKeyDown?.(e);
    if (e.key === "Escape" && v !== "") {
      e.preventDefault();
      setV("");
      sent.current = "";
      commit.current("");
    } else if (e.key === "Enter" && v !== sent.current) {
      sent.current = v;
      commit.current(v);
    }
  };
  return <input type="search" autoComplete="off" spellCheck={false} {...rest} value={v} onChange={(e) => setV(e.target.value)} onKeyDown={now} />;
}
