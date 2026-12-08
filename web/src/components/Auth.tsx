import {
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, fetchMe, signIn, signOut, type Me } from "../api";
import { authKey, endSession, tellTabs } from "../session";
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
    // Not reachable when the page opened (an upgrade rolling, the ingress restarting): keep asking.
    refetchInterval: (q) => (q.state.status === "error" && q.state.data === undefined ? 10_000 : false),
  });
  const refetch = useRef(me.refetch);
  refetch.current = me.refetch;
  useEffect(() => {
    // A 401 on any request (session expired, signed out on another tab or pod): ask who we are.
    const out = () => void refetch.current();
    const other = (e: StorageEvent) => {
      if (e.key !== authKey) return;
      if (e.newValue?.startsWith("out:")) endSession(qc);
      else void refetch.current();
    };
    window.addEventListener("sanset:signed-out", out);
    window.addEventListener("storage", other);
    return () => {
      window.removeEventListener("sanset:signed-out", out);
      window.removeEventListener("storage", other);
    };
  }, [qc]);
  if (me.data === undefined) {
    // Only before the first answer: once signed in, a failed check keeps the app (the header says the API is not answering).
    return (
      <div className="signin" role={me.isError ? "alert" : "status"} aria-busy={!me.isError}>
        <div className="signin-wait">
          <div className="brand">
            <Logo />
            SANset
          </div>
          {me.isError ? (
            <p>
              <span className="signin-error">The SANset service is not answering{me.error instanceof ApiError ? ` (HTTP ${me.error.status})` : ""}.</span>{" "}
              It may be restarting. This page tries again every 10 seconds.{" "}
              <button type="button" className="linkish" onClick={() => void me.refetch()}>
                Try now
              </button>
            </p>
          ) : (
            <p className="muted">Loading…</p>
          )}
        </div>
      </div>
    );
  }
  if (me.data === null)
    return (
      <SignIn
        onDone={() => {
          tellTabs("in");
          void qc.resetQueries();
        }}
      />
    );
  return <MeCtx.Provider value={me.data}>{children}</MeCtx.Provider>;
}

function SignIn({ onDone }: { onDone: () => void }) {
  const [user, setUser] = useState("");
  const [pw, setPw] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  // The tab title said the page and the object before: not on the sign-in page.
  useEffect(() => {
    document.title = "Sign in · SANset";
  }, []);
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
          endSession(qc);
          tellTabs("out");
        }}
      >
        Sign out
      </button>
    </span>
  );
}
