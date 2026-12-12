// Game day practice view (docs/gamedays.md): while a simulated game runs, this browser tab sends its id with every
// API read, and the API answers with the game's problem laid over the real numbers. Only this tab: sessionStorage,
// not localStorage, so another tab or another user sees the normal SANset.
const KEY = "sanset-practice";
const CLIENT_KEY = "sanset-client";
export const PRACTICE_HEADER = "X-SANset-Practice";
/** This tab's own id, on every API call: with sign-in off every browser is "anonymous", and the API keys games
 *  (one simulated game at a time, My games) by this id instead. */
export const CLIENT_HEADER = "X-Sanset-Client";

/** no: the case number ("07"); start and par: for the clock in the practice bar. Older entries lack them.
 *  blind: a detective game: SANset keeps its own verdict to itself (the API blinds its diagnoses; pages that
 *  name a cause from numbers themselves, like the LUN page, check detective()). */
export type Practice = { id: string; title: string; vm: string; vc: string; no?: string; start?: string; par?: number; blind?: boolean };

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
  refused = "";
  window.dispatchEvent(new Event("sanset:practice"));
}

/** A detective (blind) game runs in this tab: pages show numbers, not SANset's reading of them (same as detective()). */
export const blindPractice = detective;

let memClient = "";
function newId(): string {
  try {
    const b = crypto.getRandomValues(new Uint8Array(12)); // randomUUID is HTTPS-only: the site may serve plain HTTP
    return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
  } catch {
    return Math.random().toString(36).slice(2) + Date.now().toString(36);
  }
}

/** This tab's client id: made once per tab and kept in sessionStorage (a reload keeps it, another tab gets its own). */
export function clientId(): string {
  try {
    let v = sessionStorage.getItem(CLIENT_KEY);
    if (!v) {
      v = newId();
      sessionStorage.setItem(CLIENT_KEY, v);
    }
    return v;
  } catch {
    return (memClient ||= newId());
  }
}

/** Headers for an API call: this tab's client id always, and the practice id when a simulated game runs in this tab
 *  (and the API has not refused it). */
export function practiceHeaders(path: string): Record<string, string> {
  const h: Record<string, string> = { [CLIENT_HEADER]: clientId() };
  const p = practice();
  if (p && !refused && !path.startsWith("/api/gameday")) h[PRACTICE_HEADER] = p.id; // refused: the normal SANset, and the bar says why
  return h;
}

// Why the API would not show this tab's game ("this game belongs to X"): the practice bar says so.
let refused = "";
export function practiceRefused(): string {
  return refused;
}

/** The API says the game is over (stopped elsewhere, or timed out): drop it. A 403 that says whose game it is: keep the
 *  game, and let the practice bar say why this tab shows nothing simulated. */
export function practiceAnswer(r: Response) {
  const st = r.headers.get(PRACTICE_HEADER);
  if (st === "ended" && practice()) {
    setPractice(null);
    return;
  }
  if (r.status === 403 && practice()) {
    void r.clone().json().then((b: { Error?: string }) => {
      const m = b?.Error ?? "";
      if (/belongs to|not your game|another (player|tab)/i.test(m) && m !== refused) {
        refused = m.replace(/^./, (c) => c.toUpperCase()).replace(/\.$/, "");
        window.dispatchEvent(new Event("sanset:practice"));
      }
    }).catch(() => undefined);
  }
}
