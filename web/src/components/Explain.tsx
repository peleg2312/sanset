import { useMutation, useQuery } from "@tanstack/react-query";
import { api, postJSON, type AIStatus, type Explain as ExplainT } from "../api";

/** "Explain": the diagnosis in two or three plain sentences from the site's model. Without a model the verdict above already is SANset's plain wording, so the button is not shown. */
export function Explain({ vc, name }: { vc: string; name: string }) {
  const st = useQuery({ queryKey: ["ai"], queryFn: ({ signal }) => api<AIStatus>("/api/ai", signal), staleTime: Infinity, retry: false });
  const m = useMutation({ mutationFn: () => postJSON<ExplainT>("/api/ai/explain", { VC: vc, Name: name }) });
  if (!st.data?.Model) return null;
  if (m.isIdle) {
    return <button type="button" className="btn explain-btn" onClick={() => m.mutate()}>Explain in plain words</button>;
  }
  if (m.isPending) return <p className="explain note" role="status">Writing a short explanation…</p>;
  if (m.isError) return <p className="explain note" role="alert">Could not explain: {String(m.error.message)}</p>;
  const d = m.data;
  return (
    <div className="explain" role="status">
      <p>{d.Text}</p>
      <small className="note">{d.By === "sanset" ? "SANset's own summary" : d.By === "demo sample" ? "Demo sample" : `Written by ${d.By} from the checks above`}{d.Note ? `. ${d.Note}.` : ""}</small>
    </div>
  );
}
