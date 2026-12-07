import { Component, type ReactNode } from "react";

// A page chunk that fails to load is almost always a new release: `helm upgrade` replaced the
// hashed files this tab still points at. Reload once to pick up the new index.html; if it fails
// again (or the error is not a chunk load), show a plain message instead of a blank page.
const chunkError = /dynamically imported module|Importing a module script failed|Unable to preload|Loading (CSS )?chunk/i;
const flag = "sanset-chunk-reload";

export class PageBoundary extends Component<{ children: ReactNode }, { error: Error | null }> {
  state = { error: null as Error | null };

  static getDerivedStateFromError(error: Error) {
    return { error };
  }

  componentDidCatch(error: Error) {
    const last = Number(sessionStorage.getItem(flag) ?? 0);
    if (chunkError.test(error.message) && Date.now() - last > 60_000) {
      sessionStorage.setItem(flag, String(Date.now()));
      location.reload();
    }
  }

  render() {
    const e = this.state.error;
    if (!e) return this.props.children;
    const chunk = chunkError.test(e.message);
    return (
      <div className="err" role="alert">
        <b>{chunk ? "SANset was updated while this page was open." : "This page hit an error."}</b>{" "}
        {chunk ? "Reload to get the new version." : `Reload to try again. (${e.message})`}{" "}
        <button type="button" className="linkish" onClick={() => location.reload()}>Reload</button>
      </div>
    );
  }
}
