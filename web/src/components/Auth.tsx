import {
  createContext,
  useContext,
  useEffect,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { fetchMe, signIn, signOut, type Me } from "../api";
import { Logo } from "./Layout";

const MeCtx = createContext<Me | null>(null);

/** Shows the sign-in page until the API accepts a session (when sign-in is on). */
export function AuthGate({ children }: { children: ReactNode }) {
  const qc = useQueryClient();
  const me = useQuery({
    queryKey: ["me"],
    queryFn: fetchMe,
    staleTime: 60_000,
    retry: 1,
  });
  useEffect(() => {
    const out = () => qc.invalidateQueries({ queryKey: ["me"] });
    window.addEventListener("sanset:signed-out", out);
    return () => window.removeEventListener("sanset:signed-out", out);
  }, [qc]);
  if (me.isPending) return null;
  if (me.isError)
    return (
      <p className="signin-error" role="alert">
        Cannot reach the SANset API. Reload the page in a minute.
      </p>
    );
  if (me.data === null) return <SignIn onDone={() => qc.resetQueries()} />;
  return <MeCtx.Provider value={me.data}>{children}</MeCtx.Provider>;
}

function SignIn({ onDone }: { onDone: () => void }) {
  const [user, setUser] = useState("");
  const [pw, setPw] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setErr("");
    try {
      await signIn(user, pw);
      onDone();
    } catch (x) {
      setErr((x as Error).message);
      setPw("");
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="signin">
      <form onSubmit={submit} aria-labelledby="signin-title">
        <div className="brand">
          <Logo />
          SANset
        </div>
        <div className="hz" aria-hidden="true" />
        <h1 id="signin-title">Sign in</h1>
        <p className="muted">
          Use your Active Directory username and password.
        </p>
        <label>
          Username
          <input
            autoComplete="username"
            autoFocus
            value={user}
            onChange={(e) => setUser(e.target.value)}
            placeholder="jdoe or CORP\jdoe"
            required
          />
        </label>
        <label>
          Password
          <input
            type="password"
            autoComplete="current-password"
            value={pw}
            onChange={(e) => setPw(e.target.value)}
            required
          />
        </label>
        {err && (
          <p className="signin-error" role="alert">
            {err}
          </p>
        )}
        <button type="submit" disabled={busy}>
          {busy ? "Signing in…" : "Sign in"}
        </button>
      </form>
    </div>
  );
}

/** Name and sign-out in the header; nothing when sign-in is off. */
export function UserMenu() {
  const me = useContext(MeCtx);
  const qc = useQueryClient();
  if (!me?.auth || !me.user) return null;
  return (
    <span className="user">
      <span title={me.user}>{me.name || me.user}</span>
      <button
        type="button"
        className="linkish"
        onClick={async () => {
          await signOut();
          qc.clear();
          qc.invalidateQueries({ queryKey: ["me"] });
        }}
      >
        Sign out
      </button>
    </span>
  );
}
