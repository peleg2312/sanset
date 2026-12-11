import { useEffect, type ReactNode } from "react";
import { useLocation } from "react-router-dom";
import { useUrlState } from "./urlState";

/** One section of a long page. Hidden sections are not drawn (they load when opened). */
export type PageTab = {
  key: string;
  label: string;
  /** Shown as a red (crit) or amber (warn) dot with a count. */
  badge?: { n: number; tone: "crit" | "warn" };
  /** Element ids inside this tab, so a #link to one of them opens the tab. */
  ids?: string[];
  node: ReactNode;
  /** Leave the tab out (no data). */
  hide?: boolean;
};

/**
 * The lower half of a long page as tabs, so the page fits on one screen:
 * the answer and the key numbers stay on top, the rest is one click away.
 * The open tab is in the URL (?sec=), so a link or the back button keeps it.
 */
export function PageTabs({ tabs, first, label }: { tabs: PageTab[]; first?: string; label: string }) {
  const shown = tabs.filter((t) => !t.hide);
  const keys = shown.map((t) => t.key);
  const [{ sec }, set] = useUrlState({ sec: "" });
  const loc = useLocation();
  const cur = keys.includes(sec) ? sec : first && keys.includes(first) ? first : keys[0] ?? "";
  // A #link to something inside a closed tab (the answer's "why" link) opens that tab, then scrolls to it.
  const hash = loc.hash.replace(/^#/, "");
  const want = hash ? shown.find((t) => t.ids?.includes(hash)) : undefined;
  useEffect(() => {
    if (want && want.key !== cur) set({ sec: want.key });
    else if (want) requestAnimationFrame(() => document.getElementById(hash)?.scrollIntoView({ block: "start" }));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hash, want?.key, cur]);
  if (!shown.length) return null;
  const tab = shown.find((t) => t.key === cur)!;
  return (
    <section className="pn pg-tabs" aria-label={label}>
      <div className="ph tabbed">
        <div className="tabs" role="tablist" aria-label={label}>
          {shown.map((t) => (
            <button key={t.key} id={`pg-tab-${t.key}`} role="tab" type="button" aria-selected={cur === t.key} aria-controls="pg-panel" tabIndex={cur === t.key ? 0 : -1} onClick={() => set({ sec: t.key })}>
              {t.label}
              {t.badge && t.badge.n > 0 ? <span className={`ob-badge b-${t.badge.tone}`}>{t.badge.n}</span> : null}
            </button>
          ))}
        </div>
      </div>
      <div id="pg-panel" role="tabpanel" aria-labelledby={`pg-tab-${cur}`} className="pg-panel fadein" key={cur}>
        {tab.node}
      </div>
    </section>
  );
}
