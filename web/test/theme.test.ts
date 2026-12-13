// Dark theme (docs/themes.md): the build's dark twins (src/darkcss.ts), the tokens in theme.css, and text
// contrast in dark for every rule that sets both a text colour and a ground.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { addDarkRules, contrast, darkGrounds, darkRule, darkSelector, darkTokens, hexesIn, lum, mapColor, mapValue, parseColor, svgAttrRules, toHex } from "../src/darkcss.ts";
import { resolveTheme, parseChoice } from "../src/theme.ts";

const src = join(import.meta.dirname, "..", "src");
const read = (f: string) => readFileSync(join(src, f), "utf8");
const cssFiles = readdirSync(src, { recursive: true, encoding: "utf8" }).filter((f) => f.endsWith(".css"));

test("theme.css tokens are darkcss.ts's", () => {
  const blk = /:root\[data-theme="dark"\] \{([^}]*)\}/.exec(read("theme.css"));
  assert.ok(blk, "no dark token block in theme.css");
  const got: Record<string, string> = {};
  for (const m of blk[1].matchAll(/(--[\w-]+):\s*(#[0-9a-f]{6})/g)) got[m[1]] = m[2];
  for (const [k, v] of Object.entries(darkTokens)) assert.equal(got[k], v, `${k} in theme.css`);
});

test("dark text tokens reach 4.5:1 on every dark ground", () => {
  for (const t of ["--ink", "--ink-2", "--muted", "--critical-ink", "--warning", "--ok", "--fabric-a", "--fabric-b-ink"]) {
    for (const g of darkGrounds) {
      const r = contrast(darkTokens[t], g);
      assert.ok(r >= 4.5, `${t} ${darkTokens[t]} on ${g}: ${r.toFixed(2)}:1`);
    }
  }
  // Fills carry white text (buttons, pills, badges).
  for (const t of ["--ink-fill", "--ink-2-fill", "--muted-fill", "--critical-ink-fill", "--warning-fill", "--ok-fill", "--fabric-a-fill", "--fabric-b-ink-fill"]) {
    const r = contrast("#ffffff", darkTokens[t]);
    assert.ok(r >= 4.5, `white on ${t} ${darkTokens[t]}: ${r.toFixed(2)}:1`);
  }
});

test("dark twin: same specificity, right after its rule", () => {
  assert.equal(darkSelector(".a, .b:is(.c, .d)"), ':where([data-theme="dark"]) .a, :where([data-theme="dark"]) .b:is(.c, .d)');
  assert.equal(darkSelector(":root"), ':root:where([data-theme="dark"])');
  assert.equal(darkSelector("html body"), 'html:where([data-theme="dark"]) body');
  const out = addDarkRules(".a { background: #fff; padding: 2px; }\n.b { margin: 0; }\n.c { color: var(--ink); }\n");
  assert.equal(out, '.a { background: #fff; padding: 2px; }\n:where([data-theme="dark"]) .a { background: #211e2d; }\n.b { margin: 0; }\n.c { color: var(--ink); }\n');
  // Inside @media: the twin stays inside. Print, forced colors and keyframes are left alone.
  const m = addDarkRules("@media (max-width: 9px) { .a { color: #1e1b2e; } }\n@media print { .p { color: #000; } }\n@media (forced-colors: active) { .f { background: #fff; } }\n@keyframes k { from { background: #fff; } }");
  assert.match(m, /\.a \{ color: #1e1b2e; \}\n:where\(\[data-theme="dark"\]\) \.a \{ color: #ece8f3; \} \}/);
  assert.equal((m.match(/data-theme/g) ?? []).length, 1);
  // Comments with braces do not confuse it.
  assert.equal(addDarkRules("/* { */ .a { background: #fff; } /* } */"), '/* { */ .a { background: #fff; }\n:where([data-theme="dark"]) .a { background: #211e2d; } /* } */');
});

test("dark twin: tokens renamed by what they paint", () => {
  assert.equal(darkRule(".b", "background: var(--ink); color: #fff"), '\n:where([data-theme="dark"]) .b { background: var(--ink-fill); }');
  assert.equal(darkRule(".b", "color: var(--critical)"), '\n:where([data-theme="dark"]) .b { color: var(--critical-ink); }');
  assert.equal(darkRule(".b", "border: 1px solid var(--ink)"), "", "a line in --ink is light in dark: kept");
  assert.equal(darkRule(".top .x", "background: #2b2640"), "", "the header is dark in both themes");
  assert.equal(darkRule(".top", "background: var(--ink); color: #fff"), '\n:where([data-theme="dark"]) .top { background: var(--ink-fill); }');
  assert.equal(darkRule(".search .drop", "background: #fff"), '\n:where([data-theme="dark"]) .search .drop { background: #211e2d; }');
  assert.equal(mapValue("0 1px 2px rgba(30,27,46,.18)", "shadow"), "0 1px 2px rgba(30,27,46,.18)", "a shadow stays a shadow");
  assert.equal(mapValue("#1e1b2e0a", "bg"), "rgba(255,255,255,0.055)", "an ink veil becomes a light veil");
  assert.equal(mapValue("rgba(228,87,46,.42)", "bg"), "rgba(228,87,46,.42)", "a coloured veil keeps its colour");
  // A hover / pressed tint lifts above the dark panel (it went darker than the panel and did not show).
  const hov = /background: (#[0-9a-f]{6})/.exec(darkRule("tbody tr:hover", "background: #fbf7f2"))![1];
  assert.ok(lum(parseColor(hov)!) > lum(parseColor(darkTokens["--panel"])!), `hover tint ${hov} lighter than the panel`);
  assert.ok(contrast(darkTokens["--muted"], hov) >= 4.5, `muted text on the hover tint ${hov}`);
  assert.equal(darkRule(".a:hover, .a.on", "background: #fbf7f2"), '\n:where([data-theme="dark"]) .a:hover, :where([data-theme="dark"]) .a.on { background: #1b1926; }', "only pure hover rules lift");
  assert.equal(darkRule(".r:hover", "background: var(--sand-2)"), '\n:where([data-theme="dark"]) .r:hover { background: var(--lift); }', "a sand hover uses the lifted ground");
});

test("no color-mix and no CSS the browser floor lacks in the twins", () => {
  for (const f of cssFiles) {
    const out = addDarkRules(read(f)).replace(/\/\*[\s\S]*?\*\//g, "");
    assert.ok(!/color-mix\(|light-dark\(/.test(out), `${f}: color-mix/light-dark in the dark twins`);
  }
});

// Light and dark values of the tokens, for resolving var() in a rule.
function lightTokens(): Record<string, string> {
  const out: Record<string, string> = {};
  for (const blk of read("styles.css").matchAll(/(?<![\w\]]):root\s*\{([^}]*)\}/g)) for (const m of blk[1].matchAll(/(--[\w-]+):\s*(#[0-9a-fA-F]{6})\b/g)) out[m[1]] = m[2];
  return out;
}
function solid(v: string | undefined, tk: Record<string, string>): string | null {
  if (!v) return null;
  v = v.replace(/!important/, "").trim();
  const vr = /^var\((--[\w-]+)(?:,\s*([^)]+))?\)$/.exec(v);
  if (vr) return solid(tk[vr[1]] ?? vr[2], tk);
  if (/^(white|#[0-9a-fA-F]{3}|#[0-9a-fA-F]{6})$/.test(v)) return toHex(parseColor(v)!);
  return null;
}
const decl = (body: string, ...props: string[]) => {
  let out: string | undefined;
  for (const d of body.split(";")) {
    const i = d.indexOf(":");
    if (i > 0 && props.includes(d.slice(0, i).trim())) out = d.slice(i + 1).trim();
  }
  return out;
};

test("text on its own ground keeps 4.5:1 in dark where it has it in light", () => {
  const lt = lightTokens(), dt = { ...lt, ...darkTokens };
  const bad: string[] = [];
  let checked = 0;
  for (const f of cssFiles) {
    if (f === "theme.css") continue;
    const out = addDarkRules(read(f).replace(/\/\*[\s\S]*?\*\//g, ""));
    const rules = [...out.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => [m[1].trim(), m[2]] as const);
    for (let i = 0; i < rules.length; i++) {
      const [sel, body] = rules[i];
      if (sel.includes("data-theme")) continue;
      const fg = solid(decl(body, "color"), lt), bg = solid(decl(body, "background", "background-color"), lt);
      if (!fg || !bg || contrast(fg, bg) < 4.5) continue;
      const twin = rules[i + 1]?.[0].includes("data-theme") ? rules[i + 1][1] : "";
      const dfg = solid(decl(twin, "color") ?? decl(body, "color"), dt), dbg = solid(decl(twin, "background", "background-color") ?? decl(body, "background", "background-color"), dt);
      if (!dfg || !dbg) continue;
      checked++;
      const r = contrast(dfg, dbg);
      if (r < 4.5) bad.push(`${f}: ${sel} ${dfg} on ${dbg} ${r.toFixed(2)}:1`);
    }
  }
  assert.ok(checked > 40, `only ${checked} rules checked`);
  assert.deepEqual(bad, []);
});

test("SVG attribute colours: SAN path text stays readable on its dark card", () => {
  const sp = read("components/SanPath.tsx");
  const rules = svgAttrRules(hexesIn(sp));
  const textOf = (h: string) => new RegExp(`text\\[fill="${h}"\\][^{]*\\{ fill: (#[0-9a-f]{6})`).exec(rules)?.[1] ?? h;
  const shapeOf = (h: string) => new RegExp(`:not\\(tspan\\)\\[fill="${h}"\\][^{]*\\{ fill: (#[0-9a-f]{6})`).exec(rules)?.[1] ?? h;
  // Text colours drawn on the white card and on the state tints.
  for (const t of ["#1e1b2e", "#463c55", "#6a6175", "#cf3f1c", "#8a5a00", "#4b3a9c", "#a35a0c", "#2f7d6d"]) {
    for (const g of ["#fff", "#ffffff", "#fdeeea", "#fbf3e2", "#fbf7f2", "#f7f4fb", "#f1f8f6"]) {
      if (!sp.includes(`"${g}"`) || !sp.includes(`"${t}"`)) continue;
      const r = contrast(textOf(t), shapeOf(g));
      assert.ok(r >= 4.5, `SAN path text ${t} -> ${textOf(t)} on ${g} -> ${shapeOf(g)}: ${r.toFixed(2)}:1`);
    }
  }
  assert.ok(!/text\[fill="#fff"\]/.test(rules), "white badge numbers stay white");
  assert.match(rules, /:not\(tspan\)\[fill="#fff"\][^{]*\{ fill: #211e2d;/, "the white card goes dark");
});

// The canvas filter in theme.css: invert(a) then hue-rotate(180deg), as the CSS filter spec computes them.
function filtered(hex: string, a = 0.9): string {
  const [r, g, b] = parseColor(hex)!.map((x, i) => (i < 3 ? x / 255 : x));
  const inv = [r, g, b].map((x) => x * (1 - a) + (1 - x) * a);
  const c = Math.cos(Math.PI), s = Math.sin(Math.PI);
  const m = [
    [0.213 + c * 0.787 - s * 0.213, 0.715 - c * 0.715 - s * 0.715, 0.072 - c * 0.072 + s * 0.928],
    [0.213 - c * 0.213 + s * 0.143, 0.715 + c * 0.285 + s * 0.14, 0.072 - c * 0.072 - s * 0.283],
    [0.213 - c * 0.213 - s * 0.787, 0.715 - c * 0.715 + s * 0.715, 0.072 + c * 0.928 + s * 0.072],
  ];
  const out = m.map((row) => Math.max(0, Math.min(1, row[0] * inv[0] + row[1] * inv[1] + row[2] * inv[2])) * 255);
  return toHex([out[0], out[1], out[2], 1]);
}

test("charts on canvas: axis text and series readable under the dark filter", () => {
  assert.match(read("theme.css"), /main canvas \{ filter: invert\(\.9\) hue-rotate\(180deg\); \}/);
  // Axis labels (muted) and the ink dots of the flows scatter: text contrast on the panel.
  for (const t of ["#6a6175", "#1e1b2e", "#463c55"]) {
    const r = contrast(filtered(t), darkTokens["--panel"]);
    assert.ok(r >= 4.5, `${t} under the filter ${filtered(t)} on the panel: ${r.toFixed(2)}:1`);
  }
  // Series lines: at least 3:1 (non-text), and red stays reddish.
  for (const t of ["#cf3f1c", "#4b3a9c", "#e8902a", "#8a5a00"]) {
    const r = contrast(filtered(t), darkTokens["--panel"]);
    assert.ok(r >= 3, `${t} line under the filter ${filtered(t)}: ${r.toFixed(2)}:1`);
  }
  const [r, g, b] = parseColor(filtered("#cf3f1c"))!;
  assert.ok(r > g && r > b, `red series stays red: ${filtered("#cf3f1c")}`);
  // The grid stays quiet: darker than the axis text.
  assert.ok(contrast(filtered("#efe5d9"), darkTokens["--panel"]) < 1.6);
});

test("literal colour roles", () => {
  const hex = (c: string, role: Parameters<typeof mapColor>[1]) => toHex(mapColor(parseColor(c)!, role));
  assert.equal(hex("#fff", "bg"), "#211e2d");
  assert.equal(hex("#fff", "text"), "#ffffff", "white text sits on a dark fill already");
  assert.equal(hex("#cf3f1c", "bg"), "#cf3f1c", "a red fill keeps its red");
  for (const c of ["#8a5a00", "#2f6b3a", "#a0458f", "#5b6b7a"]) {
    for (const g of darkGrounds) assert.ok(contrast(hex(c, "text"), g) >= 4.5, `${c} as text on ${g}: ${hex(c, "text")}`);
  }
  // Pale tints become dark grounds that keep their hue (a red tint stays reddish).
  const [r, g, b] = parseColor(hex("#fbe9e3", "bg"))!;
  assert.ok(r > g && r > b && r < 90, `red tint: ${hex("#fbe9e3", "bg")}`);
});

test("theme choice", () => {
  assert.equal(parseChoice("dark"), "dark");
  assert.equal(parseChoice("x"), "auto");
  assert.equal(parseChoice(null), "auto");
  assert.equal(resolveTheme("auto", true), "dark");
  assert.equal(resolveTheme("auto", false), "light");
  assert.equal(resolveTheme("light", true), "light");
  assert.equal(resolveTheme("light", false, "dark"), "dark", "the wall forces its own theme");
});
