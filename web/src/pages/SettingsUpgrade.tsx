// Settings > System: the installed version, upload of an upgrade file with
// its live steps, rollback and the upgrade history (docs/upgrades.md).
// The status is never kept in localStorage (persist.ts keeps a fixed list).
import { useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, bytes, fmtDateTime } from "../api";
import { ErrLine } from "../components/Status";

// Mirrors internal/api/upgrade.go (status.json of docs/upgrades.md).
type StepState = "pending" | "running" | "done" | "failed" | "skipped";
type Step = { name: string; state: StepState; detail: string; started: string; finished: string };
type Node = { name: string; agent: string; k3s: string; staged: string[] | null; seen: string };
type Run = { from: string; to: string; result: string; at: string; by: string };
export type Upgrade = {
  installed: string; previous: string; state: "idle" | "running" | "done" | "failed" | "rolled_back"; target: string; by: string; leader: string;
  started: string; finished: string; steps: Step[]; nodes: Node[]; error: string; history: Run[];
  enabled: boolean; demo?: boolean; version: string; can_upgrade: boolean; why?: string; read_error?: string;
};

const STEP_NAMES: Record<string, string> = {
  verify: "Check file", preflight: "Check cluster", stage: "Copy to nodes", backup: "Back up",
  k3s: "Update k3s", apply: "Roll out", health: "Health check",
};
const STATE: Record<Upgrade["state"], { text: string; cls: string }> = {
  idle: { text: "Up to date", cls: "ok" }, done: { text: "Up to date", cls: "ok" }, running: { text: "Upgrading", cls: "warn" },
  failed: { text: "Last upgrade failed", cls: "crit" }, rolled_back: { text: "Rolled back", cls: "warn" },
};
const RESULT: Record<string, { text: string; cls: string }> = {
  done: { text: "Done", cls: "ok" }, failed: { text: "Failed", cls: "crit" }, rolled_back: { text: "Rolled back", cls: "warn" },
};
const MARK: Record<StepState, string> = { done: "✓", running: "", failed: "✕", skipped: "–", pending: "" };
const browserDemo = import.meta.env.VITE_DEMO === "1"; // no server to stream a file to

function secs(a: string, b: string): string {
  const d = (new Date(b).getTime() - new Date(a).getTime()) / 1000;
  if (!a || !b || !(d >= 0)) return "";
  return d < 90 ? `${Math.round(d)} s` : `${Math.round(d / 60)} min`;
}

// A refused upload is answered while the browser still sends the file, so
// the browser sees only a dropped connection. Ask the server first, and ask
// again after a drop, to show the real reason (internal/api/upgrade.go).
const check = (file: File) => api<{ ok: boolean }>(`/api/system/upgrade/check?size=${file.size}`);
class Dropped extends Error {}
const NODE_WAY = (name: string) => `Or install it on a node: copy the file there and run sudo sanset-upgrade apply ${name}`;

const PART = 8 << 20; // bytes per part; the agent takes up to 64 MiB
const RETRIES = 8; // tries in a row without progress before giving up
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/**
 * Sends the file in parts (internal/api/upgrade.go, upgradeParts). A part
 * that fails is sent again, and after a drop the upload goes on from what the
 * node holds, so a slow or flaky link only costs a part. Answers "old" when
 * the server has no parts (an older version): then the file goes whole.
 */
async function uploadParts(file: File, onProgress: (f: number) => void): Promise<"old" | void> {
  const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
  const base = `/api/system/upgrade/parts/${id}`;
  let off = 0;
  let fails = 0;
  let last = "";
  while (off < file.size) {
    try {
      const r = await fetch(`${base}?offset=${off}`, {
        method: "PUT", body: file.slice(off, Math.min(off + PART, file.size)),
        headers: { "Content-Type": "application/octet-stream", Accept: "application/json" },
      });
      if ((r.status === 404 || r.status === 405) && off === 0) return "old";
      if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
      const j = (await r.json().catch(() => ({}))) as { size?: number; Error?: string };
      if (r.ok && typeof j.size === "number") {
        off = j.size;
        fails = 0;
        onProgress(off / file.size);
        continue;
      }
      last = j.Error ?? `HTTP ${r.status}`;
      if (r.status === 409 && typeof j.size === "number") off = j.size; // the node holds another amount: go on from there
      else if (![408, 429, 502, 503, 504].includes(r.status)) throw new ApiError(r.status, last);
    } catch (e) {
      if (e instanceof ApiError) throw e;
      last = "the connection dropped";
    }
    if (++fails > RETRIES) throw new Error(`The upload stopped after ${RETRIES} tries in a row (${last}). Try again. ${NODE_WAY(file.name)}`);
    await sleep(Math.min(30_000, 1000 * 2 ** fails));
  }
  await post(`${base}/finish?size=${file.size}&name=${encodeURIComponent(file.name)}`, null).catch((e: Error) => {
    if (e instanceof ApiError) throw e;
    throw new Error("The whole file was sent, but its answer was lost. The steps below show in a minute whether the upgrade started; if not, try again.");
  });
}

/** Sends the file whole, with upload progress (fetch has none): for an older server. */
function uploadFile(file: File, onProgress: (f: number) => void): Promise<void> {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open("POST", `/api/system/upgrade?name=${encodeURIComponent(file.name)}`);
    x.setRequestHeader("Content-Type", "application/octet-stream");
    x.setRequestHeader("Accept", "application/json");
    x.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total);
    x.onload = () => {
      if (x.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
      if (x.status >= 200 && x.status < 300) return resolve();
      let msg = `HTTP ${x.status}`;
      try { msg = JSON.parse(x.responseText).Error ?? msg; } catch { /* not JSON */ }
      reject(new ApiError(x.status, msg));
    };
    x.onerror = () => reject(new Dropped());
    x.send(file);
  });
}

async function post(path: string, body: string | null, ctype?: string): Promise<void> {
  const r = await fetch(path, { method: "POST", headers: { Accept: "application/json", ...(ctype ? { "Content-Type": ctype } : {}) }, body });
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try { msg = (await r.json()).Error ?? msg; } catch { /* not JSON */ }
    throw new ApiError(r.status, msg);
  }
}

export function UpgradeSection() {
  const qc = useQueryClient();
  const [kick, setKick] = useState(0); // poll for a while after an upload, until the agent says running
  const q = useQuery({
    queryKey: ["upgrade"],
    queryFn: ({ signal }) => api<Upgrade>("/api/system/upgrade", signal),
    staleTime: 0,
    refetchInterval: (query) => (query.state.data?.state === "running" || Date.now() < kick ? 2000 : false),
  });
  const [file, setFile] = useState<File | null>(null);
  const [progress, setProgress] = useState<number | null>(null);
  const [err, setErr] = useState("");
  const [over, setOver] = useState(false);
  const [sureBack, setSureBack] = useState(false);
  const [openSteps, setOpenSteps] = useState(false);
  const input = useRef<HTMLInputElement>(null);

  if (q.isPending) return <section className="pn"><div className="ph"><h2>Version and upgrades</h2></div><span className="skel" style={{ height: 160, margin: 16 }} /></section>;
  if (q.isError) return <section className="pn"><div className="ph"><h2>Version and upgrades</h2></div><p className="err" style={{ margin: 16 }}>Upgrade status is not available: {(q.error as Error).message} <button type="button" className="btn xs" onClick={() => void q.refetch()}>Retry</button></p></section>;
  const u = q.data;
  const running = u.state === "running";
  const busy = running || progress !== null;
  const started = () => {
    setKick(Date.now() + 20_000);
    qc.invalidateQueries({ queryKey: ["upgrade"] });
  };
  const pick = (f: File | undefined) => {
    setErr("");
    if (!f) return;
    if (!/\.(tar\.gz|tgz|upgrade)$/i.test(f.name)) return setErr(`${f.name} is not an upgrade file. Use the sanset-bundle-<version>.tar.gz of the release.`);
    setFile(f);
  };
  const run = async (sample: boolean) => {
    setErr("");
    try {
      if (sample || browserDemo) {
        await post(`/api/system/upgrade?sample=1${file && !sample ? `&name=${encodeURIComponent(file.name)}` : ""}`, null);
      } else if (file) {
        await check(file);
        setProgress(0);
        try {
          if ((await uploadParts(file, setProgress)) === "old") await uploadFile(file, setProgress);
        } catch (e) {
          if (!(e instanceof Dropped)) throw e;
          const why = await check(file).then(() => "", (c: Error) => c.message);
          throw new Error(why ? `The upload was refused: ${why}` :
            `The connection dropped while sending the file. Try again. ${NODE_WAY(file.name)}`);
        }
      }
      setFile(null);
      started();
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setProgress(null);
    }
  };
  const back = async () => {
    setSureBack(false);
    setErr("");
    try {
      await post("/api/system/upgrade/rollback", "{}", "application/json");
      started();
    } catch (e) {
      setErr((e as Error).message);
    }
  };
  const st = STATE[u.state] ?? STATE.idle;
  const history = [...u.history].sort((a, b) => b.at.localeCompare(a.at)).slice(0, 30);
  const showSteps = u.steps.length > 0 && u.state !== "idle";
  const lastWasBack = u.state === "rolled_back" || (running && u.previous !== "" && u.target === u.previous);

  return (
    <section className="pn up">
      <div className="ph">
        <h2>Version and upgrades</h2>
        <div className="tools">{u.enabled && <span className={`tag ${st.cls}`}>{running ? `Upgrading to ${u.target}` : st.text}</span>}</div>
      </div>
      <dl className="up-ver">
        <div><dt>Installed</dt><dd className="mono">{u.installed}</dd></div>
        <div><dt>Previous</dt><dd className={u.previous ? "mono" : "muted"}>{u.previous || "none"}</dd></div>
        {u.version !== u.installed && !u.demo && <div><dt>This api pod</dt><dd className="mono">{u.version}</dd></div>}
      </dl>
      {u.read_error && <ErrLine onRetry={() => void q.refetch()}>Could not read the upgrade status: {u.read_error}</ErrLine>}
      {!u.enabled && <p className="note pad">{u.why}</p>}

      {u.enabled && (u.can_upgrade ? (
        <div className="up-pad">
          <div
            className={`up-drop${over ? " over" : ""}${busy ? " off" : ""}`}
            onDragOver={(e) => { e.preventDefault(); if (!busy) setOver(true); }}
            onDragLeave={() => setOver(false)}
            onDrop={(e) => { e.preventDefault(); setOver(false); if (!busy) pick(e.dataTransfer.files[0]); }}
          >
            {progress !== null ? (
              <div className="up-prog" aria-live="polite">
                <span>Uploading {file?.name} ({bytes(file?.size ?? 0)}), {Math.round(progress * 100)}%</span>
                <span className="mdb-bar"><i style={{ width: `${progress * 100}%` }} /></span>
                <small className="muted">{progress >= 1 ? "Checking the signature on the node…" : "Keep this page open until the upload ends."}</small>
              </div>
            ) : file ? (
              <div className="up-file fadein">
                <span><b>{file.name}</b> <span className="muted">{bytes(file.size)}</span></span>
                <span className="muted">SANset checks the signature first and changes nothing if the file is not right.</span>
                <span className="up-acts">
                  <button className="btn sm primary" disabled={busy} onClick={() => run(false)}>Upload and upgrade</button>
                  <button className="btn sm" onClick={() => setFile(null)}>Cancel</button>
                </span>
              </div>
            ) : (
              <>
                <span>{running ? "An upgrade is running. You can upload another file when it ends." : <>Drop the upgrade file here, or <button className="more" disabled={busy} onClick={() => input.current?.click()}>choose a file</button></>}</span>
                <small className="muted">sanset-bundle-&lt;version&gt;.tar.gz, the same file used to install</small>
              </>
            )}
            <input ref={input} type="file" accept=".tar.gz,.tgz,.upgrade,application/gzip" hidden onChange={(e) => { pick(e.target.files?.[0]); e.target.value = ""; }} />
          </div>
          {u.demo && !busy && !file && <p className="note up-sample">Demo: <button className="more" onClick={() => run(true)}>Try a sample upgrade</button> (about 20 seconds, nothing changes).</p>}
        </div>
      ) : <p className="set-why up-why">{u.why}</p>)}
      {err && <p className="err up-pad" role="alert">{err}</p>}

      {u.enabled && showSteps && (
        <div className="up-run up-pad">
          <h3>
            {running ? (lastWasBack ? `Going back to ${u.target}` : `Upgrading to ${u.target}`) : lastWasBack ? `Went back to ${u.target}` : `Last upgrade: to ${u.target}`}
            <small>{u.by && `by ${u.by}`}{u.started && `, started ${fmtDateTime(u.started)}`}{u.finished && `, ended ${fmtDateTime(u.finished)}`}</small>
            {/* A finished, good upgrade folds its steps to one line; a running, failed or rolled-back one shows them. */}
            {u.state === "done" && <small className="up-okline"> · no step failed <button type="button" className="more" aria-expanded={openSteps} onClick={() => setOpenSteps(!openSteps)}>{openSteps ? "Hide steps" : "Show steps"}</button></small>}
          </h3>
          {(u.state !== "done" || openSteps) && <ol className="up-steps" aria-live="polite">
            {u.steps.map((s) => (
              <li key={s.name} className={s.state}>
                <i aria-hidden="true">{MARK[s.state]}</i>
                <b>{STEP_NAMES[s.name] ?? s.name}</b>
                <span className="up-detail">{s.state === "pending" ? <span className="muted">Waiting</span> : s.detail}</span>
                <span className="up-dur muted">{s.state === "done" ? secs(s.started, s.finished) : s.state === "skipped" ? "skipped" : ""}</span>
              </li>
            ))}
          </ol>}
          {u.error && <p className="err">{u.error}</p>}
        </div>
      )}

      {u.enabled && u.nodes.length > 0 && (
        <table className="up-nodes">
          <thead><tr><th>Node</th><th>SANset</th><th>k3s</th><th>Versions kept</th><th>Agent seen</th></tr></thead>
          <tbody>
            {u.nodes.map((n) => (
              <tr key={n.name}>
                <td><b>{n.name}</b>{n.name === u.leader && running && <span className="tag info set-t">leads</span>}</td>
                <td className="mono">{n.agent}</td>
                <td className="mono">{n.k3s}</td>
                <td className="mono">{(n.staged ?? []).join(", ") || "–"}</td>
                <td className="muted">{n.seen ? fmtDateTime(n.seen) : "–"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}

      {u.enabled && u.previous && (
        <div className="up-back up-pad">
          {!u.can_upgrade ? <button className="btn sm" disabled title={u.why}>Roll back to {u.previous}</button> : sureBack ? (
            <span className="fadein set-sure">Go back to {u.previous}? Pods restart one at a time, so SANset stays up. <button className="btn xs danger" onClick={back}>Roll back</button> <button className="btn xs" onClick={() => setSureBack(false)}>Keep {u.installed}</button></span>
          ) : (
            <button className="btn sm" disabled={busy} title={busy ? "Wait for the running upgrade to end" : undefined} onClick={() => setSureBack(true)}>Roll back to {u.previous}</button>
          )}
          <span className="muted">Its images are still on every node, so no file is needed.</span>
        </div>
      )}

      {u.enabled && (
        <>
          <h3 className="up-h">History <span className="count">{history.length}</span></h3>
          {history.length === 0 ? <p className="empty">No upgrades yet.</p> : (
            <table className="up-hist">
              <thead><tr><th>When</th><th>From</th><th>To</th><th>Result</th><th>Who</th></tr></thead>
              <tbody>
                {history.map((h, i) => {
                  const r = RESULT[h.result] ?? { text: h.result, cls: "info" };
                  return (
                    <tr key={i}>
                      <td className="muted">{fmtDateTime(h.at)}</td>
                      <td className="mono">{h.from}</td>
                      <td className="mono">{h.to}</td>
                      <td><span className={`tag ${r.cls}`}>{r.text}</span></td>
                      <td>{h.by}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </>
      )}
      <p className="note pad">Or on any node: <code>sudo sanset-upgrade apply &lt;file&gt;</code></p>
    </section>
  );
}
