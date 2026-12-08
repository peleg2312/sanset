// Paging rules of PagedTable, without React: node --test loads this file (test/session.test.ts).

/** Whether a scrolled list asks for its next page. Never right after that page failed: each failure re-ran
 *  the asking effect, so a list scrolled to its end asked the API about twice a second while it was down.
 *  The Retry row asks again. */
export const wantNextPage = (nearEnd: boolean, q: { hasNextPage: boolean; isFetchingNextPage: boolean; isFetchNextPageError: boolean }) =>
  nearEnd && q.hasNextPage && !q.isFetchingNextPage && !q.isFetchNextPageError;
