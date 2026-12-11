// Light, dark or auto (docs/themes.md). The choice is kept in this browser (localStorage "sanset.theme");
// auto follows the system (prefers-color-scheme) and changes with it. The resolved theme is set as
// <html data-theme="light|dark">; the CSS does the rest (theme.css, darkcss.ts). The wall screen (/wall)
// is dark unless its URL says ?theme=light: it overrides the stored choice without changing it.
import { useSyncExternalStore } from "react";

export type ThemeChoice = "auto" | "light" | "dark";
export type Theme = "light" | "dark";

const storeKey = "sanset.theme";
const listeners = new Set<() => void>();
let choice: ThemeChoice = readStored();
let forced: Theme | null = null;

export function parseChoice(v: string | null | undefined): ThemeChoice {
  return v === "light" || v === "dark" ? v : "auto";
}

function readStored(): ThemeChoice {
  try {
    return parseChoice(localStorage.getItem(storeKey));
  } catch {
    return "auto";
  }
}

const mq = typeof matchMedia === "function" ? matchMedia("(prefers-color-scheme: dark)") : null;

/** The theme a choice shows, given whether the system asks for dark. */
export function resolveTheme(c: ThemeChoice, systemDark: boolean, force: Theme | null = null): Theme {
  if (force) return force;
  return c === "auto" ? (systemDark ? "dark" : "light") : c;
}

export function currentTheme(): Theme {
  return resolveTheme(choice, !!mq?.matches, forced);
}

function apply() {
  if (typeof document === "undefined") return;
  const t = currentTheme();
  const root = document.documentElement;
  if (root.dataset.theme !== t) root.dataset.theme = t;
  root.style.colorScheme = t;
  document.querySelector('meta[name="theme-color"]')?.setAttribute("content", t === "dark" ? "#0f0d17" : "#1e1b2e");
  listeners.forEach((f) => f());
}

export function setThemeChoice(c: ThemeChoice) {
  choice = c;
  try {
    if (c === "auto") localStorage.removeItem(storeKey);
    else localStorage.setItem(storeKey, c);
  } catch {
    // private mode: the choice lasts for this page only
  }
  apply();
}

/** The wall screen's own theme (null: back to the stored choice). */
export function forceTheme(t: Theme | null) {
  forced = t;
  apply();
}

mq?.addEventListener?.("change", apply);
// Another tab changed the choice.
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === storeKey) {
      choice = parseChoice(e.newValue);
      apply();
    }
  });
  // Paper stays light: print the light theme, then put the screen back.
  window.addEventListener("beforeprint", () => { document.documentElement.dataset.theme = "light"; });
  window.addEventListener("afterprint", apply);
}
apply();

const subscribe = (f: () => void) => {
  listeners.add(f);
  return () => listeners.delete(f);
};

/** The stored choice and the theme shown now; re-renders when either changes. */
export function useTheme(): { choice: ThemeChoice; theme: Theme } {
  const c = useSyncExternalStore(subscribe, () => choice);
  const t = useSyncExternalStore(subscribe, currentTheme);
  return { choice: c, theme: t };
}
