// Unsaved edits on the Settings screen. Each tab with a draft says whether it
// is dirty; switching tabs, following a link inside SANset, reloading or
// closing the window asks first instead of dropping the edits silently.
// Plain module (no React) so `npm test` can check it.

const dirty = new Set<string>();

export const LEAVE_TEXT = "You have unsaved changes on this tab. Leave without saving?";

const subs = new Set<() => void>();

/** Calls fn whenever "anything unsaved" turns on or off; returns the unsubscribe. */
export function onDirtyChange(fn: () => void): () => void {
  subs.add(fn);
  return () => { subs.delete(fn); };
}

function changed(was: boolean): void {
  if (was !== anyDirty()) for (const fn of [...subs]) fn();
}

/** Marks one tab's draft as dirty or clean. */
export function markDirty(id: string, on: boolean): void {
  const was = anyDirty();
  if (on) dirty.add(id);
  else dirty.delete(id);
  changed(was);
}

export function anyDirty(): boolean {
  return dirty.size > 0;
}

/** True when it is fine to leave: nothing unsaved, or the person said so. Clears the marks then. */
export function okToLeave(ask: (text: string) => boolean): boolean {
  if (!anyDirty()) return true;
  if (!ask(LEAVE_TEXT)) return false;
  dirty.clear();
  changed(true);
  return true;
}

/** Whether a click on this link leaves the page in-app (same origin, same window, plain left click). */
export function leavesInApp(href: string | null, target: string | null, origin: string, here: string, ev: { button: number; metaKey: boolean; ctrlKey: boolean; shiftKey: boolean; altKey: boolean }): boolean {
  if (!href || (target && target !== "_self") || ev.button !== 0 || ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) return false;
  let u: URL;
  try { u = new URL(href, here); } catch { return false; }
  if (u.origin !== origin) return false;
  const h = new URL(here);
  return u.pathname !== h.pathname; // same page (tab or filter in the URL): the page itself decides
}

/**
 * The browser's Back button. The router cannot block it, so while edits are unsaved one extra history entry with
 * the same address sits on top: Back lands on Settings itself, and the page then asks. step says what to do:
 * "stay" (put the entry back), "leave" (go one more step back) or "none" (no guard was up, or nothing unsaved).
 */
export function backStep(guarded: boolean, ask: (text: string) => boolean): "stay" | "leave" | "none" {
  if (!guarded || !anyDirty()) return "none";
  return okToLeave(ask) ? "leave" : "stay";
}
