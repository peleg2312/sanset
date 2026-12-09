// The plain state word of a source (docs/diagnostics.md). Its own module so node --test can load it.

/** The word to show for a source's state; older servers send only Status. */
export const srcState = (s: { State?: string; Status: string }): string =>
  s.State || ({ healthy: "working", unknown: "not polled yet" } as Record<string, string>)[s.Status] || s.Status;
