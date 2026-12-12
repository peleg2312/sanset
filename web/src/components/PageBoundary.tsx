import { Component, type ReactNode } from "react";
import { href } from "../base";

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
      <div className={`pb-err${chunk ? " pb-upd" : ""}`} role="alert">
        <Clouded />
        <div>
          <h1>{chunk ? "SANset was updated" : "This page hit an error"}</h1>
          <p>{chunk ? "A new version arrived while this page was open. Reload to get it." : "Reload to try again. Other pages still work."}</p>
          <div className="pb-acts">
            <button type="button" className="btn sm" onClick={() => location.reload()}>Reload</button>
            {/* A plain link: a full load of Home also clears whatever state broke this page. */}
            <a className="btn sm" href={href("/")}>Home</a>
          </div>
          {!chunk && (
            <details>
              <summary>Details</summary>
              <code>{e.message}</code>
            </details>
          )}
        </div>
      </div>
    );
  }
}

/** A sun on the horizon behind a small cloud. Decoration only. */
function Clouded() {
  return (
    <svg className="pb-art" width="64" height="52" viewBox="0 0 64 52" aria-hidden="true" focusable="false">
      <path className="sun" d="M14 36a16 16 0 0 1 32 0z" />
      <path className="cloud" d="M30 34a8 8 0 0 1 15.4-3A6.5 6.5 0 1 1 52 41H30a3.5 3.5 0 0 1 0-7z" />
      <rect className="hl" x="2" y="41" width="60" height="2.5" rx="1.25" />
      <rect className="h2" x="14" y="47" width="36" height="2.5" rx="1.25" />
    </svg>
  );
}
