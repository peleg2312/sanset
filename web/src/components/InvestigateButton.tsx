import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { postJSON, type InvRequest } from "../api";

/** Starts an investigation of an incident or object and opens its page. */
export function InvestigateButton({ req, label = "Investigate", title }: { req: InvRequest; label?: string; title?: string }) {
  const nav = useNavigate();
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  return (
    <span className="inv-btn">
      <button type="button" className="btn xs" disabled={busy}
        title={title ?? "Read the path, diagnosis, contention, changes and events for this, and test each possible cause"}
        onClick={() => {
          setBusy(true);
          setErr("");
          postJSON<{ ID: string }>("/api/investigations", req)
            .then((r) => nav(`/investigations/${r.ID}`))
            .catch((e: Error) => setErr(e.message))
            .finally(() => setBusy(false));
        }}>
        {busy ? "Starting…" : label}
      </button>
      {err && <span className="err"> {err}</span>}
    </span>
  );
}
