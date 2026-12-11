// Settings > System: the settings and state backups the upgrade agents take
// before every upgrade, rollback or restore, with restore for admins
// (internal/api/upgrade_backups.go, docs/upgrades.md "Settings backups").
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, postJSON, fmtDateTime } from "../api";
import { ErrLine } from "../components/Status";

type SecretRef = { name: string; type?: string; keys: string[] };
type Backup = {
  id: string; node: string; taken: string; kind: "upgrade" | "rollback" | "restore"; from?: string; target?: string; by?: string;
  helm_revision?: number; etcd_snapshot?: string; configmaps: string[]; secrets: SecretRef[];
};
type Backups = { backups: Backup[]; errors?: string[]; enabled: boolean; demo?: boolean; can_restore: boolean; why?: string; read_error?: string };
type Restored = { restored: string[]; saved: string; detail: string };

const KIND: Record<Backup["kind"], string> = { upgrade: "Before upgrade", rollback: "Before rollback", restore: "Before restore" };

function what(b: Backup): string {
  if (b.kind === "restore") return `state before restoring ${b.target}`;
  return [b.from, b.target].filter(Boolean).join(" → ");
}

export function BackupsSection() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["system-backups"], queryFn: ({ signal }) => api<Backups>("/api/system/backups", signal), retry: false });
  const [sure, setSure] = useState("");
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<{ text: string; bad?: boolean } | null>(null);
  if (!q.data || !q.data.enabled) return null;
  const d = q.data;
  const key = (b: Backup) => `${b.node}/${b.id}`;
  const restore = async (b: Backup) => {
    setSure("");
    setBusy(true);
    setMsg(null);
    try {
      const r = await postJSON<Restored>(`/api/system/backups/${encodeURIComponent(b.id)}/restore`, { node: b.node });
      setMsg({ text: r.detail });
      void qc.invalidateQueries({ queryKey: ["system-backups"] });
      void qc.invalidateQueries({ queryKey: ["settings"] });
    } catch (e) {
      setMsg({ text: (e as Error).message, bad: true });
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="pn up" aria-labelledby="h-bk">
      <div className="ph"><h2 id="h-bk">Settings backups</h2>
        <span className="note">Taken before every upgrade and rollback; the last 5 on each node. A rollback puts them back by itself.</span></div>
      {d.read_error && <ErrLine onRetry={() => void q.refetch()}>Could not read the backups: {d.read_error}</ErrLine>}
      {(d.errors ?? []).map((e) => <p key={e} className="note warn up-pad">Not read from {e}</p>)}
      {msg && <p className={`${msg.bad ? "err" : "note"} up-pad`} role={msg.bad ? "alert" : "status"}>{msg.text}</p>}
      {d.backups.length === 0 ? <p className="empty">No backups yet. The next upgrade takes one.</p> : (
        <table className="up-hist">
          <thead><tr><th>Taken</th><th>Why</th><th>Versions</th><th>Who</th><th>Node</th><th>Holds</th><th /></tr></thead>
          <tbody>
            {d.backups.map((b) => (
              <tr key={key(b)}>
                <td className="muted">{b.taken ? fmtDateTime(b.taken) : b.id}</td>
                <td>{KIND[b.kind] ?? b.kind}</td>
                <td className="mono">{what(b)}</td>
                <td>{b.by || "–"}</td>
                <td className="mono">{b.node}</td>
                <td className="muted" title={b.secrets.length ? `Secret names only, never values: ${b.secrets.map((s) => s.name).join(", ")}` : undefined}>
                  {b.configmaps.length ? b.configmaps.join(", ") : "–"}{b.secrets.length > 0 && `; ${b.secrets.length} Secret names`}
                  {b.helm_revision ? `; Helm revision ${b.helm_revision}` : ""}
                </td>
                <td>
                  {!d.can_restore ? <button className="btn xs" disabled title={d.why}>Restore</button> : sure === key(b) ? (
                    <span className="fadein set-sure">Put back the settings and saved state of {b.taken ? fmtDateTime(b.taken) : b.id}? Today&apos;s are saved first.
                      <button className="btn xs danger" disabled={busy} onClick={() => void restore(b)}>Restore</button>
                      <button className="btn xs" onClick={() => setSure("")}>Cancel</button></span>
                  ) : (
                    <button className="btn xs" disabled={busy || b.configmaps.length === 0} onClick={() => setSure(key(b))}>Restore</button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <p className="note pad">Restore puts back the Settings screen (triage, teams, end dates), sign-outs, plans, game days, advisories, interop,
        incidents and memory. Not config.yaml or Secret values: those stay with Helm.{d.demo ? " Demo: nothing changes." : ""}</p>
    </section>
  );
}
