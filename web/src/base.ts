// The browser demo (VITE_DEMO=1) serves the app from a sub-path and starts
// its in-browser API first; the shipped UI skips all of it.
export const demo = import.meta.env.VITE_DEMO === "1";
export const basename = demo ? location.pathname.replace(/\/(index\.html)?$/, "") || "/" : "/";
const base = basename === "/" ? "" : basename;

/** An app path as a plain <a href>: what a router Link would write, without its hooks (table cells). */
export const href = (to: string) => base + to;

/** The app path of a same-origin anchor, without the base, for navigate(); null when not in the app. */
export function appPath(a: HTMLAnchorElement): string | null {
  if (a.origin !== location.origin || (base && !a.pathname.startsWith(base))) return null;
  return a.pathname.slice(base.length) + a.search + a.hash;
}

/** Scroll behaviour for scrollIntoView: instant when the user asked the system for less motion
 *  (CSS prefers-reduced-motion does not reach scrolls started from script). */
export const smooth = (): ScrollBehavior =>
  typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth";
