// Browser demo only (VITE_DEMO=1, `make demo-web`): the real API runs in a Web
// Worker as WebAssembly (cmd/sanset-wasm) over a demo estate, and every
// fetch("/api/...") goes to it instead of a server. Never in the shipped UI.

type Pending = { resolve: (r: Response) => void; reject: (e: Error) => void };

const base = new URL(".", document.baseURI); // where the demo files are served from
const basename = location.pathname.replace(/\/(index\.html)?$/, "") || "/";

function overlay() {
  const el = document.createElement("div");
  el.className = "demo-boot";
  el.innerHTML = `<div class="demo-card"><b>SANset demo</b><p>Loading a made-up estate at the real site's scale:
    36,180 VMs, 2,540 ESXi hosts, 14 vCenters, 24 PowerMax arrays, 12 MDS switches. The real API runs in your browser.</p>
    <div class="demo-bar"><i></i></div><small>Starting…</small></div>`;
  document.body.appendChild(el);
  const bar = el.querySelector("i") as HTMLElement;
  const msg = el.querySelector("small") as HTMLElement;
  return {
    say: (s: string, frac?: number) => {
      msg.textContent = s;
      if (frac != null) bar.style.transform = `scaleX(${Math.max(0.03, Math.min(1, frac)).toFixed(3)})`;
    },
    done: () => el.remove(),
    fail: (s: string) => {
      msg.textContent = s;
      el.classList.add("demo-failed");
    },
  };
}

/**
 * Starts the in-browser API and routes /api calls to it. Resolves as soon as
 * the calls are routed, so the app draws its pages (with loading placeholders)
 * while the API and the snapshot download; calls made meanwhile wait in the
 * worker and are answered once it is ready. The progress card stays in a
 * corner until then.
 */
export async function startDemo(): Promise<void> {
  const ui = overlay();
  const worker = new Worker(new URL("demo/worker.js", base), { type: "module" });
  const pending = new Map<number, Pending>();
  let next = 1;
  const ready = new Promise<void>((resolve, reject) => {
    worker.onmessage = (ev: MessageEvent) => {
      const m = ev.data;
      if (m.kind === "progress") ui.say(m.text, m.frac);
      else if (m.kind === "ready") resolve();
      else if (m.kind === "failed") reject(new Error(m.text));
      else if (m.kind === "answer") {
        const p = pending.get(m.id);
        pending.delete(m.id);
        if (!p) return;
        if (m.error) p.reject(new Error(m.error));
        else p.resolve(new Response(m.body, { status: m.status, headers: { "Content-Type": m.type || "application/json" } }));
      }
    };
    worker.onerror = (e) => reject(new Error(e.message || "the demo worker failed to start"));
  });

  const realFetch = window.fetch.bind(window);
  window.fetch = (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    if (!url.startsWith("/api/")) return realFetch(input, init);
    // Sign-in is played in the page, answered at once so the app draws while the API loads: the demo opens
    // signed in as "Demo user"; Sign out shows the real sign-in page, and any name and password sign in again.
    if (url === "/api/me" || url === "/api/login" || url === "/api/logout") return Promise.resolve(demoAuth(url, init));
    return new Promise<Response>((resolve, reject) => {
      const id = next++;
      pending.set(id, { resolve, reject });
      const practice = new Headers(init?.headers).get("X-SANset-Practice") ?? "";
      worker.postMessage({ id, method: init?.method ?? "GET", url, body: typeof init?.body === "string" ? init.body : "", practice });
      init?.signal?.addEventListener("abort", () => {
        if (pending.delete(id)) reject(new DOMException("aborted", "AbortError"));
      });
    });
  };

  // Plain links to app paths ("/", "/#problems") would leave the demo's page:
  // keep them inside the app.
  document.addEventListener("click", (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return;
    const a = (e.target as Element).closest?.("a");
    const href = a?.getAttribute("href");
    if (!href || !href.startsWith("/") || href.startsWith("//") || a?.target) return;
    e.preventDefault();
    history.pushState({}, "", (basename === "/" ? "" : basename) + href);
    dispatchEvent(new PopStateEvent("popstate"));
  });

  worker.postMessage({ boot: true, base: base.href });
  ready.then(
    () => {
      ui.done();
      const tag = document.createElement("div");
      tag.className = "demo-tag";
      tag.textContent = "Demo: made-up estate, running in your browser";
      document.body.appendChild(tag);
    },
    (err) => ui.fail(`The demo could not start: ${(err as Error).message}`),
  );
}

const outKey = "sanset.demo.signedout";
const nameKey = "sanset.demo.user";
function demoAuth(url: string, init?: RequestInit): Response {
  const json = (status: number, v: unknown) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
  const store = (() => { try { return window.sessionStorage; } catch { return null; } })();
  if (url === "/api/logout") {
    store?.setItem(outKey, "1");
    return json(200, {});
  }
  if (url === "/api/login") {
    let user = "", password = "";
    try { ({ username: user = "", password = "" } = JSON.parse(String(init?.body ?? "{}"))); } catch { /* empty body */ }
    if (!user.trim() || !password) return json(401, { error: "Enter your user name and password." });
    store?.removeItem(outKey);
    store?.setItem(nameKey, user.trim());
    return json(200, {});
  }
  if (store?.getItem(outKey)) return json(401, { auth: true });
  const user = store?.getItem(nameKey) || "demo";
  return json(200, { auth: true, user, name: user === "demo" ? "Demo user" : user, admin: true, expires: String(Math.floor(Date.now() / 1000) + 8 * 3600) });
}
