// Calling the API: fetch, errors, query strings, links, sign-in.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { forgetAnswers } from "../persist";
import { ApiError } from "../errors";
import { withSite } from "../site";
import { fetchWithin } from "../timeout";
import { practiceAnswer, practiceHeaders } from "../practice";

/** Note: the list came in another order than asked, and why (latency order with metrics down). */
export type Page<T> = { Rows: T[]; Total: number; Note?: string };
export { ApiError, apiDown, errorText, notReached } from "../errors";

// The header, menu badges and banners ask these on every page. Off Home they
// go after the page's own answers: over plain HTTP the browser opens 6
// connections per server, and a cold page load asks 20+ at once.
const background = /^\/api\/(summary|sources|estate|expiries|problems|freshness|counts|sites|gameday\/notes|insights|rollouts)(\?|$)|^\/api\/incidents\?since=/;

export async function api<T>(path: string, signal?: AbortSignal): Promise<T> {
  const low = location.pathname !== "/" && background.test(path);
  const r = await fetchWithin(fetch, withSite(path), () => new ApiError(504, "HTTP 504"), {
    signal, headers: { Accept: "application/json", ...practiceHeaders(path) }, ...(low ? { priority: "low" as RequestPriority } : {}),
  });
  practiceAnswer(r);
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try {
      msg = (await r.json()).Error ?? msg;
    } catch {
      /* not JSON */
    }
    throw new ApiError(r.status, msg);
  }
  return r.json() as Promise<T>;
}

export const enc = encodeURIComponent;

export function qs(params: Record<string, string | number | boolean | undefined>): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === "" || v === false) continue;
    p.set(k, v === true ? "1" : String(v));
  }
  const s = p.toString();
  return s ? `?${s}` : "";
}

// "vc-a/db01" -> link into the app.
/** The name in a "vc/name" ref (the name may hold "/"). */
export function refName(ref: string): string {
  const i = ref.indexOf("/");
  return i < 0 ? ref : ref.slice(i + 1);
}

export function refLink(kind: string, ref: string): string {
  if (ref.startsWith("/")) return ref; // storage groups, arrays, switches, ports, NetApp and PowerFlex objects
  if (kind === "pvc" && ref.startsWith("ocp:")) {
    // A claim with no block device: its row on the OpenShift volumes page.
    const [cluster, ...pv] = ref.slice(4).split("/");
    return `/o/ocp-pvc${qs({ cluster, pv: pv.join("/") })}`;
  }
  if (kind === "lun" || kind === "pvc") return `/luns/${enc(ref)}`;
  if (kind === "vcenter") return `/o/vcenter${qs({ name: ref })}`; // its page: clusters, slow VMs, arrays
  const [vc, ...rest] = ref.split("/");
  const name = rest.join("/");
  if (kind === "vm") return `/vms/${enc(vc)}/${enc(name)}`;
  if (kind === "host") return `/hosts/${enc(vc)}/${enc(name)}`;
  // A datastore by name only (a change record): the LUN list finds LUNs by datastore name.
  if (kind === "datastore") return name ? `/o/datastore${qs({ vc, name })}` : `/o/datastore${qs({ name: vc })}`; // names repeat across vCenters
  return "/";
}

// Number, size and time formatters live in format.ts (tested under Node: web/test/format.test.ts).
export { bytes, rateBytes, num, ms, kilo, iopsShort, bps, mbPerSec, iops, splitText, ratio, offNormal, fmtTime, fmtWhen, fmtDateTime, fmtDayMonth, fmtDate, fmtDayHeading, localDate, browserTimeZone, copyText } from "../format";

export type Me = { auth: boolean; user?: string; name?: string };

/** Who is signed in. null = sign-in is on and nobody is signed in. */
export async function fetchMe(): Promise<Me | null> {
  const r = await fetch("/api/me", { headers: { Accept: "application/json" } });
  if (r.status === 401) return null;
  if (!r.ok) throw new ApiError(r.status, `HTTP ${r.status}`);
  return r.json();
}

export async function signIn(username: string, password: string): Promise<void> {
  const r = await fetch("/api/login", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ username, password }) });
  if (!r.ok) {
    let msg = "Sign-in failed. Try again.";
    try {
      msg = (await r.json()).error ?? msg;
    } catch {
      /* not JSON */
    }
    throw new ApiError(r.status, msg);
  }
}

export async function signOut(): Promise<void> {
  forgetAnswers(); // no estate data left in this browser after signing out
  // The API not answering does not keep the person signed in on this screen.
  await fetch("/api/logout", { method: "POST" }).catch(() => undefined);
}

/** POST JSON to the API and read JSON back. */
export async function postJSON<T>(path: string, body: unknown, signal?: AbortSignal): Promise<T> {
  const r = await fetch(withSite(path), { method: "POST", signal, headers: { Accept: "application/json", "Content-Type": "application/json", ...practiceHeaders(path) }, body: JSON.stringify(body) });
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try {
      msg = (await r.json()).Error ?? msg;
    } catch {
      /* not JSON */
    }
    throw new ApiError(r.status, msg);
  }
  return r.json() as Promise<T>;
}

export { lists } from "../lists";
