// The sign-in scene's living layer (components/Auth.tsx DuskFlow): after the one-time sunrise, light keeps flowing.
// Fabric A (left) and B (right) carry a steady stream of comets along the scene's six paths and a fan of fainter
// threads into the sun; each arrival lights its port with a ripple. The sun breathes and a slow corona turns, the
// water glints, soft aurora curtains wave high in the sky, the dark sky twinkles with a shooting star now and then, warm dust drifts up in the light sky.
// Typing sends a packet, a wrong password flashes the ports red, a correct one warps every stream into the sun.
//
// Cost (GitHub globe's lessons): one 2D canvas with pre-drawn glow sprites, the static threads on a second canvas
// drawn only on resize or theme change, device pixels capped at 1.5 and dropped to 1 when frames run slow, nothing
// drawn while the tab is hidden, half rate after three idle minutes. Same coordinates as the SVG scene (viewBox
// 1440x900, xMidYMax slice), so the comets sit exactly on the drawn paths.

export type DuskEvent = "key" | "ok" | "err";

/** Tell the living scene something happened on the card (typing, a wrong password, a correct one). */
export function duskSignal(e: DuskEvent) {
  window.dispatchEvent(new CustomEvent<DuskEvent>("sanset:dusk", { detail: e }));
}

type Pt = [number, number];
type Path = { pts: Pt[]; fab: 0 | 1; main: boolean; end: number };
type Comet = { p: Path; t: number; dur: number; hot: boolean };
type Ripple = { x: number; y: number; t: number; fab: 0 | 1 | 2 };

const VW = 1440, VH = 900, HZ = 770, SUN: Pt = [720, 770];
const ENDS: Pt[] = [[572, 758], [604, 764], [630, 768], [868, 758], [836, 764], [810, 768]];
// The scene's six drawn paths (same numbers as Dusk in Auth.tsx).
const MAIN: [Pt, Pt, Pt, Pt][] = [
  [[-10, 520], [250, 520], [390, 690], [572, 758]],
  [[-10, 610], [220, 610], [380, 720], [604, 764]],
  [[-10, 700], [180, 700], [360, 750], [630, 768]],
  [[1450, 500], [1190, 500], [1050, 690], [868, 758]],
  [[1450, 600], [1220, 600], [1060, 720], [836, 764]],
  [[1450, 690], [1260, 690], [1080, 750], [810, 768]],
];

const PAL = {
  light: { a: "#5b47c8", b: "#ee8a1c", hot: "#e4572e", red: "#cf3f1c", thread: [0.1, 0.14], sun: "#f7a640", glint: "#e4572e", sky: "#f2a35e", aur: ["#8f7cff", "#e4572e", "#c44a8f"], aurA: 0.085 },
  dark: { a: "#b9adff", b: "#ffae4a", hot: "#ffd27a", red: "#ff6a45", thread: [0.14, 0.18], sun: "#f08a3c", glint: "#ffd9a3", sky: "#f3eefc", aur: ["#7d6bff", "#ff7a45", "#d0479a"], aurA: 0.11 },
};

// A seeded random, so the fan and the stars are the same on every visit.
function rng(seed: number) {
  return () => ((seed = (seed * 16807) % 2147483647) - 1) / 2147483646;
}

function bez([p0, p1, p2, p3]: [Pt, Pt, Pt, Pt]): Pt[] {
  // 96 points evenly spaced along the length, so comets keep a steady speed.
  const raw: Pt[] = [];
  for (let i = 0; i <= 200; i++) {
    const t = i / 200, u = 1 - t;
    raw.push([
      u * u * u * p0[0] + 3 * u * u * t * p1[0] + 3 * u * t * t * p2[0] + t * t * t * p3[0],
      u * u * u * p0[1] + 3 * u * u * t * p1[1] + 3 * u * t * t * p2[1] + t * t * t * p3[1],
    ]);
  }
  const len = [0];
  for (let i = 1; i < raw.length; i++) len.push(len[i - 1] + Math.hypot(raw[i][0] - raw[i - 1][0], raw[i][1] - raw[i - 1][1]));
  const total = len[len.length - 1], out: Pt[] = [];
  for (let i = 0, j = 0; i < 96; i++) {
    const want = (i / 95) * total;
    while (j < len.length - 2 && len[j + 1] < want) j++;
    const f = (want - len[j]) / (len[j + 1] - len[j] || 1);
    out.push([raw[j][0] + (raw[j + 1][0] - raw[j][0]) * f, raw[j][1] + (raw[j + 1][1] - raw[j][1]) * f]);
  }
  return out;
}

function at(pts: Pt[], t: number): Pt {
  const f = Math.min(Math.max(t, 0), 1) * (pts.length - 1), i = Math.min(Math.floor(f), pts.length - 2), k = f - i;
  return [pts[i][0] + (pts[i + 1][0] - pts[i][0]) * k, pts[i][1] + (pts[i + 1][1] - pts[i][1]) * k];
}

function buildPaths(): Path[] {
  const r = rng(7);
  const paths: Path[] = MAIN.map((c, i) => ({ pts: bez(c), fab: i < 3 ? 0 : 1, main: true, end: i }));
  // The fan: 7 fainter threads a side, from every height of the edge, each joining one of its fabric's ports.
  for (const fab of [0, 1] as const) {
    for (let i = 0; i < 7; i++) {
      const end = fab * 3 + (i % 3);
      const [ex, ey] = ENDS[end];
      const sy = 340 + (i / 6) * 420 + (r() - 0.5) * 30;
      const mx = (x: number) => (fab ? VW - x : x);
      const ex0 = fab ? VW - ex : ex;
      const c: [Pt, Pt, Pt, Pt] = [[mx(-10), sy], [mx(150 + r() * 160), sy + (r() - 0.5) * 40], [mx(ex0 - 150 - r() * 90), ey - 30 - r() * 70], [ex, ey]];
      paths.push({ pts: bez(c), fab, main: false, end });
    }
  }
  return paths;
}

function sprite(color: string, dark: boolean): HTMLCanvasElement {
  const c = document.createElement("canvas");
  c.width = c.height = 64;
  const g = c.getContext("2d")!;
  const gr = g.createRadialGradient(32, 32, 0, 32, 32, 32);
  if (dark) {
    gr.addColorStop(0, "#ffffff");
    gr.addColorStop(0.18, color);
    gr.addColorStop(0.45, color + "55");
  } else {
    gr.addColorStop(0, color);
    gr.addColorStop(0.22, color + "dd");
    gr.addColorStop(0.5, color + "40");
  }
  gr.addColorStop(1, color + "00");
  g.fillStyle = gr;
  g.fillRect(0, 0, 64, 64);
  return c;
}

/** Runs the living layer on two canvases (back: static threads, front: everything that moves). Returns a stop. */
export function startDuskFlow(back: HTMLCanvasElement, front: HTMLCanvasElement, sun: HTMLDivElement): () => void {
  const aur = document.createElement("canvas");
  aur.className = "dusk-flow dusk-aurora";
  back.parentElement?.insertBefore(aur, back);
  const bg = back.getContext("2d"), fg = front.getContext("2d"), ag = aur.getContext("2d");
  if (!bg || !fg || !ag) {
    aur.remove();
    return () => {};
  }
  const paths = buildPaths();
  const r = rng(42);
  // Aurora: three soft curtains of light high in the sky, behind the streams.
  const curtains = [
    { y: 250, h: 170, k1: 0.0042, w1: 0.13, a1: 46, k2: 0.011, w2: 0.21, a2: 18, ph: 0, c: 0 },
    { y: 330, h: 130, k1: 0.0033, w1: -0.1, a1: 60, k2: 0.0089, w2: 0.17, a2: 22, ph: 2, c: 1 },
    { y: 190, h: 110, k1: 0.0051, w1: 0.08, a1: 34, k2: 0.013, w2: -0.19, a2: 14, ph: 4, c: 2 },
  ];
  const stars = Array.from({ length: 110 }, () => ({ x: r() * VW, y: r() * 560, s: 0.5 + r() * 1.2, ph: r() * 6.28, sp: 0.6 + r() * 1.6 }));
  const motes = Array.from({ length: 46 }, () => ({ x: r() * VW, y: 200 + r() * 570, s: 0.8 + r() * 1.8, ph: r() * 6.28, v: 6 + r() * 12 }));
  const glints = Array.from({ length: 26 }, (_, i) => ({ d: 4 + (i / 25) * 62, w: 0, x: 0, ph: r() * 6.28, sp: 0.8 + r() * 2 })).map((g) => ({ ...g, w: 14 + r() * 40, x: (r() - 0.5) * 2 }));

  let dark = document.documentElement.dataset.theme === "dark";
  let pal = dark ? PAL.dark : PAL.light;
  let spr = { a: sprite(pal.a, dark), b: sprite(pal.b, dark), hot: sprite(pal.hot, dark), red: sprite(pal.red, dark), sun: sprite(pal.sun, dark), sky: sprite(pal.sky, dark) };
  let W = 0, H = 0, dpr = Math.min(window.devicePixelRatio || 1, 1.5), s = 1, ox = 0, oy = 0;
  let tail = 12, res = 1, level = 0, cap = false, started = performance.now(), prev = performance.now(), auroraTick = false, merged = false;

  const comets: Comet[] = [];
  const ripples: Ripple[] = [];
  const next = paths.map((p, i) => (p.main ? 0.2 + (i % 3) * 0.5 : 0.6 + r() * 4));
  let warp = 0, warpT = -1, errT = -1, shoot: { x: number; y: number; t: number; dx: number } | null = null, shootNext = 4;
  let now = 0, last = performance.now(), raf = 0, idleSince = performance.now(), skip = false;
  const frames: number[] = [];

  const X = (x: number) => ox + x * s, Y = (y: number) => oy + y * s;

  function size() {
    const w = front.clientWidth, h = front.clientHeight;
    if (!w || !h) return;
    W = w; H = h;
    for (const c of [back, front]) {
      c.width = Math.round(w * dpr * res);
      c.height = Math.round(h * dpr * res);
    }
    aur.width = Math.round(w * 0.5);
    aur.height = Math.round(h * 0.5);
    s = Math.max(W / VW, H / VH);
    ox = (W - VW * s) / 2;
    oy = H - VH * s;
    drawBack();
  }

  // The breathing halo and the turning corona are drawn once into their own canvases; CSS turns and scales them on
  // the compositor (polish/signin.css .dusk-sun), so the frame loop never repaints the big soft shapes.
  function drawSun() {
    const [halo, corona] = Array.from(sun.querySelectorAll("canvas"));
    sun.style.height = `${Math.max(0, Y(HZ))}px`;
    const place = (c: HTMLCanvasElement, R: number) => {
      const px = Math.round(R * 2 * s);
      const d = Math.min(dpr, 1.25);
      c.width = c.height = Math.round(px * d);
      Object.assign(c.style, { width: `${px}px`, height: `${px}px`, left: `${X(SUN[0]) - px / 2}px`, top: `${Y(SUN[1]) - px / 2}px` });
      const g = c.getContext("2d")!;
      g.setTransform(c.width / (R * 2), 0, 0, c.width / (R * 2), c.width / 2, c.width / 2);
      g.clearRect(-R, -R, R * 2, R * 2);
      return g;
    };
    const h = place(halo, 400);
    const gr = h.createRadialGradient(0, 0, 0, 0, 0, 400);
    gr.addColorStop(0, pal.sun + (dark ? "66" : "5c"));
    gr.addColorStop(0.45, pal.sun + (dark ? "2a" : "24"));
    gr.addColorStop(1, pal.sun + "00");
    h.fillStyle = gr;
    h.fillRect(-400, -400, 800, 800);
    const c = place(corona, 540);
    c.fillStyle = pal.sun;
    const rr = rng(9);
    for (let k = 0; k < 18; k++) {
      c.rotate((Math.PI * 2) / 18);
      c.globalAlpha = (dark ? 0.06 : 0.09) * (0.5 + rr() * 0.6);
      c.beginPath();
      c.moveTo(-3, -190);
      c.lineTo(0, -(430 + rr() * 100));
      c.lineTo(3, -190);
      c.fill();
    }
  }

  function drawBack() {
    drawSun();
    bg!.setTransform(dpr * res, 0, 0, dpr * res, 0, 0);
    bg!.clearRect(0, 0, W, H);
    bg!.lineWidth = Math.max(0.8, 1 * s);
    bg!.lineCap = "round";
    for (const p of paths) {
      if (p.main) continue;
      bg!.strokeStyle = p.fab ? pal.b : pal.a;
      bg!.globalAlpha = pal.thread[p.fab];
      bg!.beginPath();
      p.pts.forEach(([x, y], i) => (i ? bg!.lineTo(X(x), Y(y)) : bg!.moveTo(X(x), Y(y))));
      bg!.stroke();
    }
    bg!.globalAlpha = 1;
  }

  function theme() {
    const d = document.documentElement.dataset.theme === "dark";
    if (d === dark) return;
    dark = d;
    pal = dark ? PAL.dark : PAL.light;
    spr = { a: sprite(pal.a, dark), b: sprite(pal.b, dark), hot: sprite(pal.hot, dark), red: sprite(pal.red, dark), sun: sprite(pal.sun, dark), sky: sprite(pal.sky, dark) };
    drawBack();
  }

  function spawn(p: Path, hot = false) {
    const base = p.main ? 2.4 + r() * 1.1 : 3 + r() * 1.6;
    comets.push({ p, t: 0, dur: hot ? 1.3 + r() * 0.4 : base, hot });
  }

  function glow(img: HTMLCanvasElement, x: number, y: number, rad: number, a: number) {
    if (a <= 0.004) return;
    fg!.globalAlpha = Math.min(a, 1);
    fg!.drawImage(img, x - rad, y - rad, rad * 2, rad * 2);
  }

  function step(dt: number) {
    now += dt;
    if (warpT >= 0) {
      warpT += dt;
      warp = Math.min(1, warpT / 0.35);
    }
    const speed = 1 + warp * 4;
    // Streams: main paths steady, fan paths sparse; a warp floods them all.
    paths.forEach((p, i) => {
      next[i] -= dt * (1 + warp * 6);
      if (next[i] <= 0) {
        spawn(p);
        next[i] = p.main ? 1.1 + r() * 1.5 : 3.5 + r() * 5;
      }
    });
    for (let i = comets.length - 1; i >= 0; i--) {
      const c = comets[i];
      c.t += (dt * speed) / c.dur;
      if (c.t >= 1) {
        comets.splice(i, 1);
        if (c.p.main || c.hot || r() < 0.35) ripples.push({ x: ENDS[c.p.end][0], y: ENDS[c.p.end][1], t: 0, fab: c.p.fab });
      }
    }
    for (let i = ripples.length - 1; i >= 0; i--) if ((ripples[i].t += dt) > 0.9) ripples.splice(i, 1);
    if (ripples.length > 40) ripples.splice(0, ripples.length - 40);
    if (dark) {
      shootNext -= dt;
      if (!shoot && shootNext <= 0) {
        shoot = { x: 200 + r() * 1000, y: 40 + r() * 200, t: 0, dx: r() < 0.5 ? -1 : 1 };
        shootNext = 7 + r() * 9;
      }
      if (shoot && (shoot.t += dt) > 1.1) shoot = null;
    }
    if (errT >= 0 && (errT += dt) > 1.2) errT = -1;
  }

  function draw() {
    const g = fg!;
    g.setTransform(1, 0, 0, 1, 0, 0);
    g.clearRect(0, 0, front.width, front.height);
    if (merged) {
      // Software drawing (no GPU): every full-screen layer costs a whole-screen blend per frame, so the aurora, the
      // threads and a still halo are copied into this one canvas instead.
      g.drawImage(aur, 0, 0, front.width, front.height);
      g.drawImage(back, 0, 0, front.width, front.height);
    }
    g.setTransform(dpr * res, 0, 0, dpr * res, 0, 0);
    if (merged) {
      g.save();
      g.beginPath();
      g.rect(0, 0, W, Y(HZ));
      g.clip();
      glow(spr.sun, X(SUN[0]), Y(SUN[1]), 360 * s, dark ? 0.3 : 0.28);
      g.restore();
    }
    g.globalCompositeOperation = dark ? "lighter" : "source-over";

    // Sky: twinkling stars (dark) or warm dust rising in the light (light).
    if (dark) {
      for (const st of stars) {
        const a = 0.25 + 0.55 * (0.5 + 0.5 * Math.sin(now * st.sp + st.ph));
        glow(spr.sky, X(st.x), Y(st.y), st.s * 3 * s, a * 0.8);
      }
      if (shoot) {
        const k = shoot.t / 1.1, hx = shoot.x + shoot.dx * k * 420, hy = shoot.y + k * 160;
        for (let j = 0; j < 16; j++) {
          const b = j / 16;
          glow(spr.sky, X(hx - shoot.dx * b * 120), Y(hy - b * 46), (3.2 - b * 2.4) * s, (1 - b) * Math.sin(k * Math.PI) * 0.9);
        }
      }
    } else {
      for (const m of motes) {
        const y = 770 - ((770 - m.y + now * m.v) % 570);
        const x = m.x + Math.sin(now * 0.4 + m.ph) * 14;
        const fade = Math.min(1, (770 - y) / 80) * Math.min(1, (y - 200) / 120);
        glow(spr.sun, X(x), Y(y), m.s * 4 * s, 0.32 * fade);
      }
    }

    // A correct password: the sun flares as every stream pours in (the steady halo and corona are CSS, see drawSun).
    if (warp > 0) {
      g.save();
      g.beginPath();
      g.rect(0, 0, W, Y(HZ));
      g.clip();
      glow(spr.sun, X(SUN[0]), Y(SUN[1]), (330 + 260 * warp) * s, 0.6 * warp);
      g.restore();
      g.globalCompositeOperation = dark ? "lighter" : "source-over";
    }

    // Water: glints shimmer in the sun's reflection, narrower further down.
    for (const gl of glints) {
      const y = HZ + gl.d;
      const spread = 240 * (1 - gl.d / 80);
      const x = SUN[0] + gl.x * spread + Math.sin(now * 0.3 + gl.ph) * 20;
      const a = Math.max(0, Math.sin(now * gl.sp + gl.ph)) * (dark ? 0.55 : 0.4);
      if (a < 0.02) continue;
      g.globalAlpha = a;
      g.fillStyle = pal.glint;
      g.fillRect(X(x - gl.w / 2), Y(y), gl.w * s, Math.max(1, 1.6 * s));
    }

    // Comets with tails, then the ports lighting up.
    for (const c of comets) {
      const img = errT >= 0 ? spr.red : c.hot ? spr.hot : c.p.fab ? spr.b : spr.a;
      const rad = (c.p.main ? 9 : 6) * s * (c.hot ? 1.5 : 1);
      const fadeIn = Math.min(1, c.t * 8), len = (c.p.main ? 0.12 : 0.08) * (1 + warp * 1.5);
      const col = errT >= 0 ? pal.red : c.hot ? pal.hot : c.p.fab ? pal.b : pal.a;
      // The tail: one stroke fading from clear to the comet's colour; the head: a glow sprite.
      const t0 = Math.max(0, c.t - len), [hx, hy] = at(c.p.pts, c.t), [tx, ty] = at(c.p.pts, t0);
      const gr = g.createLinearGradient(X(tx), Y(ty), X(hx), Y(hy));
      gr.addColorStop(0, col + "00");
      gr.addColorStop(1, col);
      g.strokeStyle = gr;
      g.lineWidth = (c.p.main ? 2.4 : 1.6) * s * (c.hot ? 1.3 : 1);
      g.lineCap = "round";
      g.globalAlpha = fadeIn * (c.p.main ? 0.9 : 0.6);
      g.beginPath();
      for (let j = 0; j <= tail; j++) {
        const [x, y] = at(c.p.pts, t0 + ((c.t - t0) * j) / tail);
        if (j) g.lineTo(X(x), Y(y));
        else g.moveTo(X(x), Y(y));
      }
      g.stroke();
      glow(img, X(hx), Y(hy), rad, fadeIn * (c.p.main ? 1 : 0.7));
    }
    for (const rp of ripples) {
      const k = rp.t / 0.9, img = errT >= 0 ? spr.red : rp.fab ? spr.b : spr.a;
      glow(img, X(rp.x), Y(rp.y), (8 + 10 * (1 - k)) * s, (1 - k) * 0.9);
      g.globalAlpha = (1 - k) * 0.7;
      g.strokeStyle = errT >= 0 ? pal.red : rp.fab ? pal.b : pal.a;
      g.lineWidth = 1.4 * s;
      g.beginPath();
      g.arc(X(rp.x), Y(rp.y), (4 + 22 * k) * s, 0, Math.PI * 2);
      g.stroke();
    }
    g.globalAlpha = 1;
    g.globalCompositeOperation = "source-over";
  }

  // Curtains of light: thin columns whose height and baseline wave slowly, each shimmering on its own beat. They are
  // soft and slow, so they live on their own half-resolution canvas redrawn every other frame: a fraction of the cost.
  function drawAurora() {
    const g = ag!, k = 0.5;
    g.setTransform(k, 0, 0, k, 0, 0);
    g.clearRect(0, 0, W, H);
    if (dark) g.globalCompositeOperation = "lighter";
    else g.globalCompositeOperation = "source-over";
    for (const c of curtains) {
      const col = pal.aur[c.c];
      const top = Y(c.y - c.h - c.a1 - c.a2), bot = Y(c.y + c.a1 + c.a2);
      const gr = g.createLinearGradient(0, top, 0, bot);
      gr.addColorStop(0, col + "00");
      gr.addColorStop(0.55, col);
      gr.addColorStop(0.8, col + "88");
      gr.addColorStop(1, col + "00");
      g.fillStyle = gr;
      for (let x = -20; x < VW + 20; x += 8) {
        const base = c.y + c.a1 * Math.sin(x * c.k1 + now * c.w1 + c.ph) + c.a2 * Math.sin(x * c.k2 - now * c.w2);
        const h = c.h * (0.55 + 0.45 * Math.sin(x * 0.0061 + now * 0.23 + c.ph));
        g.globalAlpha = pal.aurA * (0.6 + 0.4 * Math.max(0, Math.sin(x * 0.012 + now * 0.5 + c.ph))) * (1 + warp);
        g.fillRect(X(x), Y(base - h), 8.6 * s, h * s);
      }
    }
    g.globalAlpha = 1;
  }

  function frame(t: number) {
    raf = requestAnimationFrame(frame);
    // Idle three minutes, or a machine far too slow for full rate: every other frame; input brings full rate back.
    if ((cap || t - idleSince > 180_000) && (skip = !skip)) return;
    // A hitch (a GC, the tab waking) must not make the comets jump: at most two frames' worth of motion per frame.
    const dt = Math.min((t - last) / 1000, 1 / 30);
    last = t;
    // A slow machine (GitHub globe's trick: watch the frame rate, step quality down): fewer device pixels, then one
    // smaller canvas holding everything with a still sun, and only below ~20 fps, half rate with short tails. The first 1.5 seconds are
    // not judged (the sunrise and the page load are still settling).
    if (t - started > 1500) frames.push((t - prev) / 1000);
    prev = t;
    if (frames.length >= 45) {
      const avg = frames.reduce((a, b) => a + b, 0) / frames.length;
      frames.length = 0;
      if (level < 2 && avg > 0.021) {
        // Far too slow (under 30 fps): straight to the one-canvas step.
        level = avg > 0.033 ? 2 : level + 1;
        if (level === 1 && dpr > 1) dpr = 1;
        else {
          level = 2;
          res = 0.6;
          merged = true;
          for (const el of [aur, back, sun]) el.style.visibility = "hidden";
        }
        size();
      } else if (level === 2 && avg > 0.05 && !cap) {
        cap = true;
        tail = 6;
      }
    }
    step(dt);
    draw();
    if ((auroraTick = !auroraTick)) drawAurora();
  }

  const onEvent = (e: Event) => {
    const d = (e as CustomEvent<DuskEvent>).detail;
    if (d === "key") {
      const mains = paths.filter((p) => p.main);
      spawn(mains[Math.floor(r() * mains.length)], true);
    } else if (d === "ok") warpT = 0;
    else if (d === "err") {
      errT = 0;
      for (const [x, y] of ENDS) ripples.push({ x, y, t: 0, fab: 2 });
    }
  };
  const wake = () => (idleSince = performance.now());
  const vis = () => {
    cancelAnimationFrame(raf);
    if (document.visibilityState === "visible") {
      last = performance.now();
      raf = requestAnimationFrame(frame);
    }
  };
  const ro = new ResizeObserver(size);
  ro.observe(front);
  const mo = new MutationObserver(theme);
  mo.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
  window.addEventListener("sanset:dusk", onEvent);
  window.addEventListener("pointermove", wake, { passive: true });
  window.addEventListener("keydown", wake);
  document.addEventListener("visibilitychange", vis);
  size();
  // Warm start: the first streams are already on their way when the layer fades in.
  for (const p of paths) if (p.main || r() < 0.4) comets.push({ p, t: r() * 0.8, dur: p.main ? 2.6 : 3.4, hot: false });
  vis();
  return () => {
    aur.remove();
    for (const el of [back, sun]) el.style.visibility = "";
    cancelAnimationFrame(raf);
    ro.disconnect();
    mo.disconnect();
    window.removeEventListener("sanset:dusk", onEvent);
    window.removeEventListener("pointermove", wake);
    window.removeEventListener("keydown", wake);
    document.removeEventListener("visibilitychange", vis);
  };
}
