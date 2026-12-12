// Game day practice view (docs/gamedays.md): while a simulated game runs, this browser tab sends its id with every
// API read, and the API answers with the game's problem laid over the real numbers. Only this tab: sessionStorage,
// not localStorage, so another tab or another user sees the normal SANset.
const KEY = "sanset-practice";
export const PRACTICE_HEADER = "X-SANset-Practice";

/** blind: a detective game: SANset keeps its own verdict to itself (the API blinds its diagnoses; pages that
 * name a cause from numbers themselves, like the LUN page, check detective()). */
export type Practice = { id: string; title: string; vm: string; vc: string; blind?: boolean };

export function practice(): Practice | null {
  try {
    const v = sessionStorage.getItem(KEY);
    return v ? (JSON.parse(v) as Practice) : null;
  } catch {
    return null;
  }
}

/** A detective game runs in this tab: pages must not name the cause they read from the numbers. */
export function detective(): boolean {
  return !!practice()?.blind;
}

export function setPractice(p: Practice | null) {
  try {
    if (p) sessionStorage.setItem(KEY, JSON.stringify(p));
    else sessionStorage.removeItem(KEY);
  } catch {
    /* storage off: the game still runs, only the overlay is not seen */
  }
  window.dispatchEvent(new Event("sanset:practice"));
}

/** Headers for an API call: the practice id when a simulated game runs in this tab. */
export function practiceHeaders(path: string): Record<string, string> {
  const p = practice();
  return p && !path.startsWith("/api/gameday") ? { [PRACTICE_HEADER]: p.id } : {};
}

/** The API says the game is over (stopped elsewhere, or timed out): drop it. */
export function practiceAnswer(r: Response) {
  if (r.headers.get(PRACTICE_HEADER) === "ended" && practice()) setPractice(null);
}
