import {
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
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
  // Before the first answer, and when nobody is signed in, one screen: the scene stays mounted across both, so
  // the wait card turning into the sign-in card does not restart the sunset.
  // {auth:true} without a user (an older API or proxy answering 200) also means nobody is signed in.
  const out = me.data === null || (me.data !== undefined && me.data.auth && !me.data.user);
  if (me.data === undefined || out) {
    const waiting = me.data === undefined;
    return (
      <div className={`signin${waiting ? " signin-waiting" : ""}`}>
        <Dusk />
        {waiting ? (
          // Only before the first answer: once signed in, a failed check keeps the app (the header says the API is not answering).
          <div className="signin-card signin-wait" role={me.isError ? "alert" : "status"} aria-busy={!me.isError}>
            <CardBrand />
            <div className="signin-body">
              {me.isError ? (
                <>
                  <h1>Can't reach SANset</h1>
                  <p>
                    The service is not answering{me.error instanceof ApiError ? ` (HTTP ${me.error.status})` : ""}. It may be restarting:
                    this page tries again every 10 seconds.
                  </p>
                  <button type="button" className="signin-go" onClick={() => void me.refetch()} disabled={me.isFetching}>
                    {me.isFetching ? <><Spinner /> Trying…</> : "Try now"}
                  </button>
                </>
              ) : (
                <p className="signin-connecting">
                  <Spinner /> Connecting…
                </p>
              )}
            </div>
            <Trust />
          </div>
        ) : (
          <SignIn
            onDone={() => {
              tellTabs("in");
              void qc.resetQueries();
            }}
          />
        )}
      </div>
    );
  }
  return <MeCtx.Provider value={me.data}>{children}</MeCtx.Provider>;
}

/** The sign-in background: dusk sky, a sun on the horizon, fabric A and B paths drawn in once. Decoration only. */
function Dusk() {
  return (
    <div className="dusk" aria-hidden="true">
      <svg className="dusk-scene" viewBox="0 0 1440 900" preserveAspectRatio="xMidYMax slice" focusable="false">
        <defs>
          <linearGradient id="dusk-sky" x1="0" y1="0" x2="0" y2="1">
            <stop className="dusk-sky-1" offset="0" />
            <stop className="dusk-sky-2" offset=".5" />
            <stop className="dusk-sky-3" offset=".85" />
            <stop className="dusk-sky-4" offset="1" />
          </linearGradient>
          <linearGradient id="dusk-sun" x1="0" y1="0" x2="0" y2="1">
            <stop className="dusk-sun-1" offset="0" />
            <stop className="dusk-sun-2" offset="1" />
          </linearGradient>
          <clipPath id="dusk-above">
            <rect width="1440" height="770" />
          </clipPath>
        </defs>
        <rect width="1440" height="770" fill="url(#dusk-sky)" />
        <g className="dusk-stars">
          <circle cx="180" cy="120" r="1.2" /><circle cx="420" cy="70" r="1" /><circle cx="610" cy="160" r="1.4" />
          <circle cx="930" cy="90" r="1" /><circle cx="1160" cy="150" r="1.3" /><circle cx="1310" cy="60" r="1" />
          <circle cx="80" cy="300" r="1" /><circle cx="1380" cy="330" r="1.2" />
        </g>
        <g clipPath="url(#dusk-above)">
          <g className="dusk-sunrise">
            <circle className="dusk-glow" cx="720" cy="770" r="300" />
            <circle className="dusk-glow" cx="720" cy="770" r="230" />
            <circle cx="720" cy="770" r="165" fill="url(#dusk-sun)" />
          </g>
        </g>
        <rect className="dusk-ground" x="0" y="770" width="1440" height="130" />
        <rect className="dusk-h1" x="0" y="769" width="1440" height="3" />
        <rect className="dusk-h2" x="200" y="786" width="1040" height="3" rx="1.5" />
        <rect className="dusk-h3" x="420" y="803" width="600" height="3" rx="1.5" />
        <g className="dusk-paths" fill="none">
          <path className="dusk-a" pathLength="1" d="M-10 560 C 260 560 380 700 560 760" />
          <path className="dusk-a" pathLength="1" d="M-10 650 C 200 650 360 730 600 766" />
          <path className="dusk-b" pathLength="1" d="M1450 540 C 1180 540 1060 700 880 760" />
          <path className="dusk-b" pathLength="1" d="M1450 640 C 1240 640 1080 730 840 766" />
        </g>
        <g className="dusk-nodes">
          <circle className="dusk-na" cx="560" cy="760" r="3.5" /><circle className="dusk-na" cx="600" cy="766" r="3.5" />
          <circle className="dusk-nb" cx="880" cy="760" r="3.5" /><circle className="dusk-nb" cx="840" cy="766" r="3.5" />
        </g>
      </svg>
    </div>
  );
}

function CardBrand() {
  return (
    <div className="brand signin-brand">
      <Logo />
      <span className="wm">SAN<b>set</b></span>
    </div>
  );
}

function Trust() {
  return (
    <p className="signin-trust">
      <svg width="14" height="14" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
        <path d="M12 3l8 3v6c0 4.5-3.4 8.2-8 9-4.6-.8-8-4.5-8-9V6z M8.5 12l2.5 2.5 4.5-5" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
      </svg>
      Read-only. SANset never changes your systems.
    </p>
  );
}

function Spinner() {
  return <span className="signin-spin" aria-hidden="true" />;
}

function Eye({ off }: { off: boolean }) {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" aria-hidden="true" focusable="false" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d="M2 12s3.6-7 10-7 10 7 10 7-3.6 7-10 7S2 12 2 12z" />
      <circle cx="12" cy="12" r="3" />
      {off && <path d="M4 4l16 16" />}
    </svg>
  );
}

function SignIn({ onDone }: { onDone: () => void }) {
  const [user, setUser] = useState("");
  const [pw, setPw] = useState("");
  const [show, setShow] = useState(false);
  const [caps, setCaps] = useState(false);
  const [err, setErr] = useState("");
  const [tries, setTries] = useState(0);
  const [busy, setBusy] = useState(false);
  const pwRef = useRef<HTMLInputElement>(null);
  // The tab title said the page and the object before: not on the sign-in page.
  useEffect(() => {
    document.title = "SANset";
  }, []);
  async function submit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setErr("");
    try {
      await signIn(user, pw);
      onDone();
    } catch (x) {
      setErr((x as Error).message);
      setTries((n) => n + 1);
      setPw("");
      pwRef.current?.focus();
    } finally {
      setBusy(false);
    }
  }
  const capsKey = (e: KeyboardEvent<HTMLInputElement>) => setCaps(e.getModifierState?.("CapsLock") ?? false);
  // Two classes with the same shake: switching between them replays it on every wrong password.
  const shake = tries ? (tries % 2 ? " shake-a" : " shake-b") : "";
  return (
    <form className={`signin-card${shake}`} onSubmit={submit} aria-labelledby="signin-title" aria-busy={busy}>
      <CardBrand />
      <div className="signin-body">
        <div className="signin-head">
          <h1 id="signin-title">Sign in</h1>
          <p className="muted">Use your Active Directory account.</p>
        </div>
        <label className="signin-field">
          <span>Username</span>
          <input
            name="username"
            autoComplete="username"
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoFocus
            value={user}
            onChange={(e) => setUser(e.target.value)}
            placeholder="jdoe"
            required
          />
        </label>
        <div className="signin-field">
          <label htmlFor="signin-pw">Password</label>
          <div className="signin-pw">
            <input
              id="signin-pw"
              ref={pwRef}
              name="password"
              type={show ? "text" : "password"}
              autoComplete="current-password"
              value={pw}
              onChange={(e) => setPw(e.target.value)}
              onKeyDown={capsKey}
              onKeyUp={capsKey}
              onBlur={() => setCaps(false)}
              aria-describedby="signin-caps"
              required
            />
            <button
              type="button"
              className="signin-eye"
              aria-label={show ? "Hide password" : "Show password"}
              aria-pressed={show}
              title={show ? "Hide password" : "Show password"}
              onClick={() => {
                setShow((v) => !v);
                pwRef.current?.focus();
              }}
            >
              <Eye off={show} />
            </button>
          </div>
          <p id="signin-caps" className="signin-caps" aria-live="polite">
            {caps ? "Caps Lock is on." : ""}
          </p>
        </div>
        <div className="signin-msg">
          {err && (
            <p className="signin-error" role="alert">
              {err}
            </p>
          )}
        </div>
        <button type="submit" className="signin-go" disabled={busy}>
          {busy ? <><Spinner /> Signing in…</> : "Sign in"}
        </button>
      </div>
      <Trust />
    </form>
  );
}

/** Name and sign-out in the header; nothing when sign-in is off. */
export function UserMenu() {
  const me = useContext(MeCtx);
  const qc = useQueryClient();
  if (!me?.auth || !me.user) return null;
  return (
    <span className="user">
      <span className="who" title={me.user}>
        <span className="user-ini" aria-hidden="true">{initials(me.name || me.user)}</span>
        {me.name || me.user}
      </span>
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

/** Two letters at most for the header disc: "Jane Doe" -> "JD", "jdoe@corp" and "CORP\\jdoe" -> "J". */
function initials(n: string): string {
  const words = n.replace(/^.*\\/, "").replace(/@.*$/, "").split(/[\s._-]+/).filter(Boolean);
  return words.slice(0, 2).map((w) => w[0]).join("").toUpperCase() || "?";
}
