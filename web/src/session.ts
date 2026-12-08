// Signing out, for this tab and the others of this browser. No value imports: node --test loads it (test/session.test.ts).
import type { QueryClient } from "@tanstack/react-query";

// Other tabs learn of a sign-in or sign-out here: the storage event fires in every other tab of this browser.
export const authKey = "sanset.auth";
export function tellTabs(what: "in" | "out") {
  try {
    localStorage.setItem(authKey, `${what}:${Date.now()}`);
  } catch {
    /* storage blocked: other tabs find out at their next request (a 401) */
  }
}

/** Signs this tab out: no estate data is kept or shown, and the sign-in page shows at once (AuthGate reads
 *  ["me"]). The URL stays, so signing in again opens the same page. Not qc.clear(): that also dropped the
 *  ["me"] query the sign-in gate watches, so after Sign out the app stayed on screen with every request
 *  failing with HTTP 401 until a reload. */
export function endSession(qc: QueryClient) {
  void qc.cancelQueries();
  qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "me" });
  qc.setQueryData(["me"], null);
}
