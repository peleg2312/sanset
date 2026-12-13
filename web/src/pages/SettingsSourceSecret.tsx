// A source's password (or token) on Settings > Sources: typed here, it goes to
// the credentials Secret on Save and the source's password_file is set by
// SANset (internal/api/settings_passwords.go). Never shown back. The file
// path way stays: "Use a file instead". Test signs in once, read-only.
import { useState, type ReactNode } from "react";
import { postJSON, errorText } from "../api";

type Src = { name: string; type: string; password?: string; password_file: string; token_file?: string; was?: string } & Record<string, unknown>;

export function SecretFields<T extends Src>({ x, ro, label, fileKey, fileField, creds, secretsDir, problem, onChange }: {
  x: T; ro: boolean; label: string; problem?: string; fileKey: "password_file" | "token_file";
  fileField: ReactNode; // the existing file path input, with its hint
  creds: string; secretsDir: string; onChange: (p: Partial<T>) => void;
}) {
  const typed = x.password ?? "";
  const file = String(x[fileKey] ?? "");
  const ownKey = file.startsWith(`${secretsDir.replace(/\/$/, "")}/src-`);
  const hasFile = file !== "" && !file.endsWith("/");
  const [showFile, setShowFile] = useState(!creds || (hasFile && !ownKey));
  const [test, setTest] = useState<{ ok: boolean; detail: string } | null>(null);
  const [testing, setTesting] = useState(false);
  const run = async () => {
    setTesting(true);
    setTest(null);
    try {
      const { password: _pw, ...source } = x;
      void _pw;
      setTest(await postJSON<{ ok: boolean; detail: string }>("/api/settings/sources/test", { source, password: typed }));
    } catch (e) {
      setTest({ ok: false, detail: errorText(e) });
    } finally {
      setTesting(false);
    }
  };
  const hint = typed
    ? "saved to the Secret on Save, then never shown"
    : hasFile ? (ownKey ? "saved in the Secret; type to replace it" : `from file ${file.split("/").pop()}; type to replace it`) : "kept in the Kubernetes Secret, never shown";
  return (
    <>
      {creds && (
        <label className="set-f">
          <span>{label}</span>
          <input className={`inp sm${problem ? " bad" : ""}`} aria-invalid={!!problem} title={problem} type="password" value={typed} disabled={ro} autoComplete="new-password" spellCheck={false}
            placeholder={hasFile ? "•••••••• saved" : `type the ${label.toLowerCase()}`} aria-label={`${label} of ${x.name || "the new source"}`}
            onChange={(e) => { onChange({ password: e.target.value || undefined } as Partial<T>); setTest(null); }} />
          <small>{problem ? `Type the ${label.toLowerCase()}` : hint}</small>
        </label>
      )}
      {showFile && fileField}
      {!ro && (
        <div className="set-f set-sec-test" role="group" aria-label="Test sign-in">
          <span>Sign-in</span>
          <div className="set-sec-row">
            <button type="button" className="btn sm" disabled={testing || !x.name.trim()} onClick={() => void run()}>{testing ? "Testing…" : "Test sign-in"}</button>
            {creds && <button type="button" className="more" onClick={() => setShowFile(!showFile)}>{showFile ? "Hide file path" : "Use a file instead"}</button>}
          </div>
          <small>{typed ? "uses the password typed above, once" : "one read-only sign-in, nothing saved"}</small>
        </div>
      )}
      {test && <p className={`note set-sec-res ${test.ok ? "set-gl-ok" : "warn"}`} role="status">{test.ok ? "Works: " : "Failed: "}{test.detail}</p>}
    </>
  );
}
