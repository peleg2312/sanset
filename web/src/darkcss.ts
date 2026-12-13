// Dark theme for every stylesheet, made at build time (vite.config.ts, plugin "sanset-dark").
//
// The pages' CSS files hold literal light colours (#fff panels, sand tints, dark text). Rewriting them all by
// hand would touch every area's file, and every new rule would need a dark twin. Instead the build adds,
// right after each rule that sets a colour, a twin rule for the dark theme:
//
//   .card { background: #fff; color: var(--ink); }
//   :where([data-theme="dark"]) .card { background: #211e2d; }
//
// :where() adds no specificity and the twin sits right after its rule, so the cascade is the same as in the
// light theme: whatever wins in light wins in dark. Colours are mapped by what they paint (docs/themes.md):
// backgrounds go dark, text goes light enough for 4.5:1, lines go dark but stay visible, fills of data
// (red, amber, fabric colours) keep their hue. Tokens (var(--ink) ...) switch on their own in theme.css; only
// a token used as a FILL is renamed in the twin (--ink is light text in dark, so an ink button uses --ink-fill).
// No color-mix(): the site's browser floor is Chrome 109 / Firefox ESR 115.
//
// Pure functions, no DOM: the build (node) and web/test/theme.test.ts use them.

export type RGBA = [number, number, number, number];
export type Role = "text" | "line" | "bg" | "shape" | "shadow";

/** Dark values of the design tokens. theme.css holds the same values (web/test/theme.test.ts checks they agree). */
export const darkTokens: Record<string, string> = {
  "--sand": "#16141f",
  "--sand-2": "#1b1926",
  "--line": "#3a3448",
  "--line-2": "#2c2839",
  "--ink": "#ece8f3",
  "--ink-2": "#cfc8dc",
  "--muted": "#aaa1b8",
  "--critical": "#cf3f1c",
  "--critical-ink": "#ff9478",
  "--warning": "#e8b04e",
  "--ok": "#74c584",
  "--fabric-a": "#ada0f2",
  "--fabric-b": "#e8902a",
  "--fabric-b-ink": "#f2aa5c",
  // A token used as a background (an ink button, a red pill): the fill keeps white text readable.
  "--ink-fill": "#4a4268",
  "--ink-2-fill": "#5a5178",
  "--muted-fill": "#6a6175",
  "--critical-ink-fill": "#b4350f",
  "--warning-fill": "#8a5a00",
  "--ok-fill": "#2f6b3a",
  "--fabric-a-fill": "#4b3a9c",
  "--fabric-b-ink-fill": "#a35a0c",
  // The surface most panels and tables sit on (light: #fff).
  "--panel": "#211e2d",
  // A hover / pressed ground: a step lighter than the panel (light hovers use --sand-2, darker than white).
  "--lift": "#2a2633",
  "--on-fill": "#f8f3ec",
};

/** The darkest and the lightest ground text is drawn on in the dark theme: text is checked against both. */
export const darkGrounds = ["#16141f", "#211e2d", "#2c2839", "#33292f"];

// Literal light colours with a fixed dark twin: the tokens' own light values and the common panel greys.
const fixed: Record<string, Partial<Record<Role, string>>> = {
  "#ffffff": { bg: "#211e2d", shape: "#211e2d", line: "#3a3448" },
  "#f8f3ec": { bg: "#16141f", shape: "#16141f", line: "#3a3448" },
  "#fbf7f2": { bg: "#1b1926", shape: "#1b1926" },
  "#e8ddd0": { bg: "#3a3448", line: "#3a3448", shape: "#3a3448" },
  "#efe5d9": { bg: "#2c2839", line: "#2c2839", shape: "#2c2839" },
  "#1e1b2e": { text: "#ece8f3", line: "#ece8f3", shape: "#ece8f3" },
  "#463c55": { text: "#cfc8dc", line: "#cfc8dc", shape: "#cfc8dc" },
  "#6a6175": { text: "#aaa1b8", line: "#8f86a0", shape: "#aaa1b8" },
  "#cf3f1c": { text: "#ff9478" },
  "#b4350f": { text: "#ff9478" },
  "#8a5a00": { text: "#e8b04e" },
  "#4b3a9c": { text: "#ada0f2", line: "#8d80c4" },
  "#a35a0c": { text: "#f2aa5c" },
  "#2f6b3a": { text: "#74c584" },
};

// Tokens renamed in the twin by role: a light token that is text in dark cannot be a fill under white text.
const varRename: Partial<Record<Role, Record<string, string>>> = {
  // Sand as text is light text on an ink fill: in dark the sand is the dark ground, so it uses --on-fill.
  text: { "--critical": "--critical-ink", "--fabric-b": "--fabric-b-ink", "--sand": "--on-fill", "--sand-2": "--on-fill" },
  bg: {
    "--ink": "--ink-fill", "--ink-2": "--ink-2-fill", "--muted": "--muted-fill", "--critical-ink": "--critical-ink-fill",
    "--warning": "--warning-fill", "--ok": "--ok-fill", "--fabric-a": "--fabric-a-fill", "--fabric-b-ink": "--fabric-b-ink-fill",
  },
};
varRename.shape = varRename.bg;
// In a hover / pressed rule the sand grounds (darker than the panel in dark) become the lifted ground.
const liftRename: Record<string, string> = { "--sand": "--lift", "--sand-2": "--lift" };

export function parseColor(c: string): RGBA | null {
  c = c.trim().toLowerCase();
  if (c === "white") return [255, 255, 255, 1];
  if (c === "black") return [0, 0, 0, 1];
  if (c[0] === "#") {
    let h = c.slice(1);
    if (h.length === 3 || h.length === 4) h = [...h].map((x) => x + x).join("");
    if (h.length !== 6 && h.length !== 8) return null;
    const n = (i: number) => parseInt(h.slice(i, i + 2), 16);
    return [n(0), n(2), n(4), h.length === 8 ? Math.round((n(6) / 255) * 1000) / 1000 : 1];
  }
  const m = /^rgba?\(([^)]*)\)$/.exec(c);
  if (!m) return null;
  const p = m[1].split(/[\s,/]+/).filter(Boolean).map((x) => (x.endsWith("%") ? parseFloat(x) / 100 : parseFloat(x)));
  if (p.length < 3 || p.some((x) => Number.isNaN(x))) return null;
  return [p[0], p[1], p[2], p.length > 3 ? p[3] : 1];
}

const hex2 = (n: number) => Math.round(Math.max(0, Math.min(255, n))).toString(16).padStart(2, "0");
export function toHex([r, g, b, a]: RGBA): string {
  return a >= 1 ? `#${hex2(r)}${hex2(g)}${hex2(b)}` : `rgba(${Math.round(r)},${Math.round(g)},${Math.round(b)},${Math.round(a * 1000) / 1000})`;
}

/** WCAG relative luminance. */
export function lum([r, g, b]: RGBA | number[]): number {
  const f = (v: number) => { const x = v / 255; return x <= 0.03928 ? x / 12.92 : Math.pow((x + 0.055) / 1.055, 2.4); };
  return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
}
export function contrast(a: string, b: string): number {
  const x = lum(parseColor(a)!), y = lum(parseColor(b)!);
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

function toHsl([r, g, b]: RGBA): [number, number, number] {
  r /= 255; g /= 255; b /= 255;
  const mx = Math.max(r, g, b), mn = Math.min(r, g, b), l = (mx + mn) / 2;
  if (mx === mn) return [0, 0, l];
  const d = mx - mn;
  const s = l > 0.5 ? d / (2 - mx - mn) : d / (mx + mn);
  const h = mx === r ? (g - b) / d + (g < b ? 6 : 0) : mx === g ? (b - r) / d + 2 : (r - g) / d + 4;
  return [h * 60, s, l];
}
function fromHsl(h: number, s: number, l: number, a = 1): RGBA {
  const k = (n: number) => (n + h / 30) % 12;
  const q = s * Math.min(l, 1 - l);
  const f = (n: number) => l - q * Math.max(-1, Math.min(k(n) - 3, 9 - k(n), 1));
  return [f(0) * 255, f(8) * 255, f(4) * 255, a];
}

// Sand and beige greys read as "neutral" in light; in dark they become the theme's violet-grey.
function neutral(h: number, s: number, l: number): boolean {
  return s < 0.12 || (l > 0.6 && h >= 18 && h <= 50 && s < 0.7) || (l < 0.5 && s < 0.25);
}

/** Lightest dark ground text has to clear (the hover/tint grounds). */
const textGround = "#33292f";

/** Raise lightness until the colour reaches `want`:1 on the given dark ground. */
function lighten(c: RGBA, want: number, ground = textGround): RGBA {
  let [h, s, l] = toHsl(c);
  if (neutral(h, s, l)) { h = 262; s = Math.min(s, 0.16); }
  s = Math.min(s, 0.75);
  l = Math.max(l, 0.55);
  let out = fromHsl(h, s, l, c[3]);
  while (l < 0.97 && contrast(toHex([...out.slice(0, 3), 1] as RGBA), ground) < want) {
    l += 0.01;
    out = fromHsl(h, s, l, c[3]);
  }
  return out;
}

function darken(c: RGBA, top: number): RGBA {
  let [h, s, l] = toHsl(c);
  if (neutral(h, s, l)) { h = 258; s = 0.14; } else s = Math.min(s, 0.5);
  return fromHsl(h, s, top + (1 - l) * 0.45, c[3]);
}

/**
 * The dark-theme twin of one literal colour, by what it paints. `lift`: the rule is a hover / pressed state.
 * In light a hover darkens white a little; mapped like a ground it went darker than the dark panel and did
 * not show. Its twin is lighter than the panel instead (hue kept), so hover lifts in dark.
 */
export function mapColor(c: RGBA, role: Role, lift = false): RGBA {
  const hex = toHex([c[0], c[1], c[2], 1]);
  const L = lum(c);
  if (lift && role === "bg" && c[3] >= 1 && L > 0.6 && hex !== "#ffffff") return darken(c, 0.16);
  const f = c[3] >= 1 ? fixed[hex]?.[role] : undefined;
  if (f) return parseColor(f)!;
  if (c[3] < 1) {
    // Overlays and shadows: a dark veil (ink at 4%) becomes a light one; a light veil stays.
    if (role === "shadow") return c;
    if (role === "text") return lighten(c, 4.5);
    return L < 0.3 && toHsl(c)[1] < 0.3 ? [255, 255, 255, Math.min(0.9, c[3] * 1.4)] : c;
  }
  switch (role) {
    case "text":
      // Light text sits on a dark fill already (the ink header, a red pill): keep it.
      return L > 0.45 ? c : lighten(c, 4.6);
    case "bg":
      return L > 0.35 ? darken(c, 0.1) : c;
    case "line":
    case "shadow":
      return L > 0.35 ? darken(c, 0.2) : L < 0.12 ? lighten(c, 3) : c;
    case "shape":
      return L > 0.35 ? darken(c, 0.1) : L < 0.06 ? lighten(c, 3) : c;
  }
}

const colorRe = /#[0-9a-fA-F]{3,8}\b|rgba?\([^()]*\)|\b(?:white|black)\b/g;
const varRe = /var\(\s*(--[\w-]+)/g;

/** The value with every colour mapped for the role; tokens renamed where their fill differs. */
export function mapValue(v: string, role: Role, literals = true, lift = false): string {
  const out = !literals ? v : v.replace(colorRe, (m) => {
    const c = parseColor(m);
    if (!c) return m;
    const d = toHex(mapColor(c, role, lift));
    return d === toHex(c) ? m : d;
  });
  const ren = lift && role === "bg" ? { ...varRename.bg, ...liftRename } : varRename[role];
  return ren ? out.replace(varRe, (m, name: string) => (ren[name] ? m.replace(name, ren[name]) : m)) : out;
}

/** What a property paints, or null when it holds no colour. */
export function roleOf(prop: string, selector: string): Role | null {
  if (prop.startsWith("--")) return null;
  if (prop === "color" || prop === "caret-color" || prop === "-webkit-text-fill-color" || prop.startsWith("text-decoration") || prop === "text-emphasis-color") return "text";
  if (prop.startsWith("border") || prop.startsWith("outline") || prop.startsWith("column-rule") || prop === "stroke" || prop === "accent-color") return "line";
  if (prop === "box-shadow" || prop === "text-shadow" || prop === "filter") return "shadow";
  if (prop.startsWith("background")) return "bg";
  if (prop === "fill") return /\btext\b|tspan/.test(selector) ? "text" : "shape";
  if (prop === "stop-color" || prop === "flood-color") return "shape";
  return null;
}

/** Top-level comma split (keeps :is(a, b) whole). */
function splitTop(s: string, sep: string): string[] {
  const out: string[] = [];
  let depth = 0, q = "", start = 0;
  for (let i = 0; i < s.length; i++) {
    const ch = s[i];
    if (q) { if (ch === q && s[i - 1] !== "\\") q = ""; continue; }
    if (ch === '"' || ch === "'") q = ch;
    else if (ch === "(" || ch === "[") depth++;
    else if (ch === ")" || ch === "]") depth--;
    else if (ch === sep && depth === 0) { out.push(s.slice(start, i)); start = i + 1; }
  }
  out.push(s.slice(start));
  return out;
}

const DARK = '[data-theme="dark"]';

/** The selector for the dark twin: no added specificity. */
export function darkSelector(sel: string): string {
  return splitTop(sel, ",").map((p) => {
    p = p.trim();
    const root = /^(:root|html)(?![\w-])/.exec(p);
    if (root) return `${root[1]}:where(${DARK})${p.slice(root[1].length)}`;
    return `:where(${DARK}) ${p}`;
  }).join(", ");
}

/** The dark twin of one rule, or "" when it sets no colour. */
// The header is dark in both themes: its own rules need no twin (its search drop-down is a light panel and does).
const alwaysDark = /^(\.top\b(?!.*\.drop)|\.brand\b|\.meta\b|\.search(:not\(\.hero\))? (input|kbd)\b)/;

export function darkRule(selector: string, body: string): string {
  if (selector.includes("data-theme")) return "";
  // Header rules keep their literal colours; a token fill is still renamed (--ink is light text in dark).
  const keep = splitTop(selector, ",").every((p) => alwaysDark.test(p.trim()));
  // Hover / pressed states (every part of the selector): their light tints lift above the panel in dark.
  const lift = splitTop(selector, ",").every((p) => /:hover|:active/.test(p));
  const decls: string[] = [];
  for (const d of splitTop(body, ";")) {
    const i = d.indexOf(":");
    if (i < 0) continue;
    const prop = d.slice(0, i).trim().toLowerCase();
    const val = d.slice(i + 1).trim();
    const role = roleOf(prop, selector);
    if (!role || !val) continue;
    const dv = mapValue(val, role, !keep, lift);
    if (dv !== val) decls.push(`${prop}: ${dv}`);
  }
  return decls.length ? `\n${darkSelector(selector)} { ${decls.join("; ")}; }` : "";
}

// Comments become spaces of the same length, so positions match the source.
function blankComments(s: string): string {
  return s.replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, " "));
}

function matchBrace(s: string, i: number): number {
  let depth = 0, q = "";
  for (; i < s.length; i++) {
    const ch = s[i];
    if (q) { if (ch === q && s[i - 1] !== "\\") q = ""; continue; }
    if (ch === '"' || ch === "'") q = ch;
    else if (ch === "{") depth++;
    else if (ch === "}" && --depth === 0) return i;
  }
  return s.length;
}

/**
 * The stylesheet with a dark twin after each rule that sets a colour. Skipped: @keyframes, @font-face,
 * print (paper stays light) and forced colors (Windows picks the colours there).
 */
export function addDarkRules(src: string): string {
  const s = blankComments(src);
  const inserts: [number, string][] = [];
  const block = (i: number): number => {
    let start = i;
    while (i < s.length) {
      const ch = s[i];
      if (ch === "}") return i;
      if (ch === ";") { start = ++i; continue; }
      if (ch === '"' || ch === "'") { const e = s.indexOf(ch, i + 1); i = e < 0 ? s.length : e + 1; continue; }
      if (ch !== "{") { i++; continue; }
      const prelude = s.slice(start, i).trim();
      if (prelude.startsWith("@")) {
        const group = /^@(media|supports|layer|container|document)\b/.test(prelude) && !/print|forced-colors/.test(prelude);
        const end = group ? block(i + 1) : matchBrace(s, i);
        i = end + 1;
      } else {
        const end = matchBrace(s, i);
        const body = s.slice(i + 1, end);
        if (!body.includes("{")) {
          const twin = darkRule(prelude, body);
          if (twin) inserts.push([end + 1, twin]);
        }
        i = end + 1;
      }
      start = i;
    }
    return i;
  };
  block(0);
  let out = "", last = 0;
  for (const [at, text] of inserts) { out += src.slice(last, at) + text; last = at; }
  return out + src.slice(last);
}

/** Hex colours written in the UI's TSX (SVG fill/stroke attributes, chart colours). */
export function hexesIn(src: string): string[] {
  return [...new Set((src.match(/"#[0-9a-fA-F]{3}(?:[0-9a-fA-F]{3})?"/g) ?? []).map((m) => m.slice(1, -1)))];
}

/**
 * Dark twins for colours set as SVG attributes (the SAN path, the flows scatter, sparklines): CSS beats a
 * presentation attribute, so `svg text[fill="#1e1b2e"]` repaints it without touching the component.
 */
export function svgAttrRules(hexes: string[]): string {
  const out: string[] = [];
  const P = `:where(${DARK}) svg`;
  for (const h of [...new Set(hexes)].sort()) {
    const c = parseColor(h);
    if (!c) continue;
    const t = toHex(mapColor(c, "text")), s = toHex(mapColor(c, "shape")), l = toHex(mapColor(c, "line")), own = toHex(c);
    if (t !== own) out.push(`${P} text[fill="${h}"], ${P} tspan[fill="${h}"] { fill: ${t}; }`);
    if (s !== own) out.push(`${P} :not(text):not(tspan)[fill="${h}"], ${P} stop[stop-color="${h}"] { fill: ${s}; stop-color: ${s}; }`);
    if (l !== own) out.push(`${P} [stroke="${h}"] { stroke: ${l}; }`);
  }
  return out.join("\n");
}
