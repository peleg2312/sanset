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
import { Link, useLocation } from "react-router-dom";
import { Logo } from "./Layout";
import { HeaderPop } from "./HeaderPop";
import { ThemeRows } from "./ThemeMenu";
import { duskSignal, startDuskFlow } from "../duskflow";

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
  // A correct sign-in plays a short way in (about 1 s, polish/signin.css "Way in"): the card says welcome and lifts
  // away, the sun rises and its light fills the screen, then the app comes in (body.ss-enter). The session check runs
  // meanwhile, so the wait is the animation or the API, whichever is longer.
  const [entering, setEntering] = useState("");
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
  // The sign-in page is the whole screen: corner notes (the browser demo's tag and loading card) hide behind it.
  const onSignIn = me.data === undefined || out;
  useEffect(() => {
    document.body.classList.toggle("signin-on", onSignIn);
  }, [onSignIn]);
  if (me.data === undefined || out) {
    const waiting = me.data === undefined;
    return (
      <div className={`signin${waiting ? " signin-waiting" : ""}${entering ? " signin-entering" : ""}`}>
        <Dusk />
        {entering && <BarMorph />}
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
            welcome={entering}
            onDone={async (user) => {
              tellTabs("in");
              duskSignal("ok");
              setEntering(user || " ");
              const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
              const [next] = await Promise.all([fetchMe().catch(() => undefined), new Promise((r) => setTimeout(r, reduced ? 0 : 940))]);
              qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "me" });
              if (next === undefined) void qc.resetQueries({ queryKey: ["me"] });
              else qc.setQueryData(["me"], next);
              if (!reduced && next) enterApp();
              setEntering("");
            }}
          />
        )}
      </div>
    );
  }
  return <MeCtx.Provider value={me.data}>{children}</MeCtx.Provider>;
}

/** The sign-in background, played once in about 2.5 s: the dusk sky warms, hills rise, the sun comes up with its
 *  reflection on the water, fabric A and B paths draw in towards it and one pulse of light runs along each to the
 *  sun, where the ends light up with a ripple. Decoration only; transform, opacity and stroke-dashoffset only, nothing
 *  repeats, so Chrome composites it cheaply; reduced motion shows the finished scene. */
function Dusk() {
  const a = ["M-10 520 C 250 520 390 690 572 758", "M-10 610 C 220 610 380 720 604 764", "M-10 700 C 180 700 360 750 630 768"];
  const b = ["M1450 500 C 1190 500 1050 690 868 758", "M1450 600 C 1220 600 1060 720 836 764", "M1450 690 C 1260 690 1080 750 810 768"];
  const ends = [[572, 758], [604, 764], [630, 768], [868, 758], [836, 764], [810, 768]];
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
          <linearGradient id="dusk-warm" x1="0" y1="0" x2="0" y2="1">
            <stop className="dusk-warm-1" offset=".35" />
            <stop className="dusk-warm-2" offset="1" />
          </linearGradient>
          <linearGradient id="dusk-sun" x1="0" y1="0" x2="0" y2="1">
            <stop className="dusk-sun-1" offset="0" />
            <stop className="dusk-sun-2" offset="1" />
          </linearGradient>
          <radialGradient id="dusk-halo">
            <stop className="dusk-halo-1" offset="0" />
            <stop className="dusk-halo-2" offset="1" />
          </radialGradient>
          <clipPath id="dusk-above">
            <rect width="1440" height="770" />
          </clipPath>
        </defs>
        <rect width="1440" height="770" fill="url(#dusk-sky)" />
        <rect className="dusk-warm" width="1440" height="770" fill="url(#dusk-warm)" />
        <g className="dusk-stars">
          <circle cx="180" cy="120" r="1.2" /><circle cx="420" cy="70" r="1" /><circle cx="610" cy="160" r="1.4" />
          <circle cx="930" cy="90" r="1" /><circle cx="1160" cy="150" r="1.3" /><circle cx="1310" cy="60" r="1" />
          <circle cx="80" cy="300" r="1" /><circle cx="1380" cy="330" r="1.2" />
        </g>
        <g clipPath="url(#dusk-above)">
          <circle className="dusk-halo" cx="720" cy="770" r="420" fill="url(#dusk-halo)" />
          <g className="dusk-sunrise">
            <g className="dusk-rays">
              {[-62, -38, -14, 14, 38, 62].map((r) => <g key={r} transform={`rotate(${r} 720 770)`}><rect x="717" y="400" width="6" height="200" rx="3" /></g>)}
            </g>
            <circle className="dusk-glow" cx="720" cy="770" r="240" />
            <circle cx="720" cy="770" r="165" fill="url(#dusk-sun)" />
          </g>
          <path className="dusk-hill dusk-hill-far" d="M0 770 L0 712 C 160 680 300 700 430 724 C 520 740 600 748 660 770 Z M1440 770 L1440 704 C 1290 676 1150 694 1010 722 C 920 740 840 750 780 770 Z" />
          <path className="dusk-hill dusk-hill-near" d="M0 770 L0 742 C 140 726 260 736 380 752 C 450 760 500 766 540 770 Z M1440 770 L1440 738 C 1300 722 1180 734 1060 750 C 990 760 940 766 900 770 Z" />
        </g>
        <rect className="dusk-ground" x="0" y="770" width="1440" height="130" />
        <g className="dusk-water">
          <rect className="dusk-h1" x="0" y="769" width="1440" height="3" />
          <rect className="dusk-h2" x="470" y="784" width="500" height="4" rx="2" />
          <rect className="dusk-h3" x="560" y="799" width="320" height="3" rx="1.5" />
          <rect className="dusk-h4" x="640" y="812" width="160" height="3" rx="1.5" />
        </g>
        <g className="dusk-paths" fill="none">
          {a.map((d) => <path key={d} className="dusk-a" pathLength="1" d={d} />)}
          {b.map((d) => <path key={d} className="dusk-b" pathLength="1" d={d} />)}
        </g>
        <g className="dusk-pulses" fill="none">
          {a.map((d) => <path key={d} className="dusk-pa" pathLength="1" d={d} />)}
          {b.map((d) => <path key={d} className="dusk-pb" pathLength="1" d={d} />)}
        </g>
        <g className="dusk-nodes">
          {ends.map(([x, y], i) => (
            <g key={i} className={i < 3 ? "dusk-na" : "dusk-nb"}>
              <circle className="dusk-ring" cx={x} cy={y} r="10" />
              <circle className="dusk-dot" cx={x} cy={y} r="3.5" />
            </g>
          ))}
        </g>
      </svg>
      <DuskFlow />
    </div>
  );
}

/** After the sunrise, the scene keeps living (duskflow.ts): streams of light on both fabrics, a breathing sun, water
 *  glints, stars or warm dust. Two canvases over the SVG; starts once the one-time pass is done, stops when the tab is
 *  hidden, never runs with reduced motion (the finished SVG scene stays). */
function DuskFlow() {
  const back = useRef<HTMLCanvasElement>(null);
  const front = useRef<HTMLCanvasElement>(null);
  const sun = useRef<HTMLDivElement>(null);
  const [on, setOn] = useState(() => !window.matchMedia?.("(prefers-reduced-motion: reduce)").matches);
  useEffect(() => {
    const mq = window.matchMedia?.("(prefers-reduced-motion: reduce)");
    const f = () => setOn(!mq?.matches);
    mq?.addEventListener?.("change", f);
    return () => mq?.removeEventListener?.("change", f);
  }, []);
  useEffect(() => {
    if (!on || !back.current || !front.current || !sun.current || typeof ResizeObserver === "undefined") return;
    let stop = () => {};
    const t = window.setTimeout(() => (stop = startDuskFlow(back.current!, front.current!, sun.current!)), 1700);
    return () => {
      window.clearTimeout(t);
      stop();
    };
  }, [on]);
  if (!on) return null;
  return (
    <>
      <div ref={sun} className="dusk-flow dusk-sun">
        <canvas className="dusk-sun-halo" />
        <canvas className="dusk-sun-corona" />
      </div>
      <canvas ref={back} className="dusk-flow dusk-flow-back" />
      <canvas ref={front} className="dusk-flow" />
    </>
  );
}

/** The way in: the card's dark brand bar grows into the app's top bar (same gradient, same sunset stripe, the logo
 *  glides to its place), while the card fades and the sun sets behind it. The app then mounts under it, header in the
 *  same place, so nothing jumps. One element, about 0.6 s; the rest is opacity and transform. */
function BarMorph() {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const bar = el.current;
    const from = document.querySelector(".signin-card .signin-brand")?.getBoundingClientRect();
    if (!bar || !from || !bar.animate) return;
    const h = 59; // the app's .top at one row (10 + 36 + 13 px); a wrapped header still lines up at the top
    bar.animate(
      [
        { top: `${from.top}px`, left: `${from.left}px`, width: `${from.width}px`, height: `${from.height}px`, borderRadius: "16px 16px 0 0" },
        { top: "0px", left: "0px", width: `${window.innerWidth}px`, height: `${h}px`, borderRadius: "0px" },
      ],
      { duration: 620, delay: 300, easing: "cubic-bezier(.65, 0, .2, 1)", fill: "both" },
    );
  }, []);
  return (
    <div ref={el} className="signin-morph" aria-hidden="true">
      <span className="brand"><Logo /><span className="wm">SAN<b>set</b></span></span>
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

function Tick() {
  return (
    <svg className="signin-tick" width="18" height="18" viewBox="0 0 24 24" aria-hidden="true" focusable="false" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round">
      <path pathLength="1" d="M5 12.5l4.5 4.5L19 7.5" />
    </svg>
  );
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

/** The app's way in after a correct sign-in: header, menu and page come in once (polish/signin.css "Way in"). */
function enterApp() {
  const b = document.body;
  b.classList.remove("ss-enter");
  void b.offsetWidth; // restart when signing in twice in a row
  b.classList.add("ss-enter");
  window.setTimeout(() => b.classList.remove("ss-enter"), 1100);
}

function SignIn({ onDone, welcome }: { onDone: (user: string) => void | Promise<void>; welcome: string }) {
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
      void onDone(user.trim());
    } catch (x) {
      setErr((x as Error).message);
      duskSignal("err");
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
            onChange={(e) => {
              if (e.target.value.length > user.length) duskSignal("key");
              setUser(e.target.value);
            }}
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
              onChange={(e) => {
                if (e.target.value.length > pw.length) duskSignal("key");
                setPw(e.target.value);
              }}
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
        <button type="submit" className={`signin-go${welcome ? " ok" : ""}`} disabled={busy || !!welcome}>
          {welcome ? <><Tick /> Welcome{welcome.trim() ? `, ${welcome.trim().replace(/^.*\\/, "").replace(/@.*$/, "")}` : ""}</> : busy ? <><Spinner /> Signing in…</> : "Sign in"}
        </button>
      </div>
      <Trust />
    </form>
  );
}

/** Name and sign-out in the header; nothing when sign-in is off. */
/** True when sign-in is on and someone is signed in (the header folds guide and theme into the user menu). */
export function useSignedIn(): boolean {
  const me = useContext(MeCtx);
  return !!(me?.auth && me.user);
}

export function UserMenu() {
  const me = useContext(MeCtx);
  const qc = useQueryClient();
  const { pathname } = useLocation();
  if (!me?.auth || !me.user) return null;
  const name = me.name || me.user;
  return (
    <HeaderPop id="user" className="user" label={`Signed in as ${name}`} title={name}
      button={<span className="user-ini" dir="auto">{initials(name)}</span>}>
      {(close) => <>
        <div className="hpop-who">
          <span className="user-ini big" dir="auto" aria-hidden="true">{initials(name)}</span>
          <span className="hpop-l">
            {/* A name like "Dana Levi (Storage team)" shows the part in brackets on its own line; dir=auto keeps a
                Hebrew name's words and brackets in the right order and alignment. */}
            <b dir="auto">{name.replace(/\s*\([^)]*\)\s*/g, " ").trim() || name}</b>
            {(name.match(/\(([^)]*)\)/g) ?? []).map((g) => <small key={g} dir="auto">{g.slice(1, -1)}</small>)}
            {me.name && me.name !== me.user && <small dir="auto">{me.user}</small>}
          </span>
        </div>
        {/* On narrow windows the guide and theme buttons leave the bar and live here (polish/topbar.css). */}
        <div className="hpop-narrow">
          <div className="hpop-sep" />
          <Link className="hpop-row" role="menuitem" data-item="Guide" to={pathname === "/guide" ? "/guide" : `/guide?for=${encodeURIComponent(pathname)}`} onClick={() => close(false)}>
            <svg className="ic" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18z M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.6.3-1 .8-1 1.5v.7 M12 17h.01" /></svg>
            <span className="hpop-l"><b>Guide</b></span>
          </Link>
          <div className="hpop-h" aria-hidden="true">Theme</div>
          <ThemeRows onPick={() => close()} />
        </div>
        <div className="hpop-sep" />
        <button
          type="button"
          role="menuitem"
          data-item="Sign out"
          className="hpop-row"
          onClick={async () => {
            close(false);
            await signOut();
            endSession(qc);
            tellTabs("out");
          }}
        >
          <svg className="ic" viewBox="0 0 24 24" aria-hidden="true"><path d="M15 4h4v16h-4 M10 8l-4 4 4 4 M6 12h10" /></svg>
          <span className="hpop-l"><b>Sign out</b></span>
        </button>
      </>}
    </HeaderPop>
  );
}

/** Two letters at most for the header disc: "Jane Doe" -> "JD", "jdoe@corp" and "CORP\\jdoe" -> "J". */
function initials(n: string): string {
  const words = n.replace(/\([^)]*\)/g, " ").replace(/^.*\\/, "").replace(/@.*$/, "").split(/[\s._-]+/).filter(Boolean);
  return words.slice(0, 2).map((w) => w[0]).join("").toUpperCase() || "?";
}
