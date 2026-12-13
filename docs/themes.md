# Dark mode and the NOC wall screen

## Dark mode

Every page has a light and a dark look. The theme button in the header (moon/sun/half circle; inside the user
menu on windows under 1100 px) opens a small menu: **Auto** (follows the computer's light/dark setting, and
changes with it), **Light** or **Dark**.
The choice is kept in this browser only (localStorage `sanset.theme`), not on the server. Printing
always uses the light look.

How it works (for developers):

- `web/src/theme.css` holds the dark values of the design tokens (`--sand`, `--ink`, `--critical-ink`,
  `--warning`, `--fabric-a` ...) under `:root[data-theme="dark"]`. `web/src/theme.ts` sets
  `<html data-theme="light|dark">` from the choice.
- Page CSS files keep their light colours. At build time the Vite plugin `sanset-dark`
  (`web/vite.config.ts`, logic in `web/src/darkcss.ts`) adds right after each rule that sets a colour a
  twin for dark: `:where([data-theme="dark"]) .card { background: #211e2d; }`. `:where()` adds no
  specificity and the twin sits next to its rule, so whatever wins in light wins in dark. New CSS needs
  nothing: its twin is made on the next build.
- Colours are mapped by what they paint: backgrounds go dark (tints keep their hue), text gets light
  enough for 4.5:1 on every dark ground, lines go dark but stay visible, shadows stay. Red, amber and
  fabric fills keep their colour. A token used as a fill is renamed in the twin (`--ink` is light text in
  dark, so an ink button uses `--ink-fill`; `color: var(--critical)` uses `--critical-ink`).
- Hover and pressed rules (every part of the selector has `:hover` or `:active`) lift instead of sinking: a light
  tint, or `var(--sand-2)`, becomes a ground a step lighter than the panel (`--lift`), so row and button hovers show.
- Hand-set dark rules for the shared controls (primary button, pop-up surfaces, selected rows, sort arrows) are in
  `web/src/polish/dark-shared.css`.
- The header is dark in both themes; its rules keep their colours. Its popovers (site, theme, user menu;
  `components/HeaderPop.tsx`, `polish/topbar.css`) follow the theme through the tokens.
- SVG colours written as attributes in the TSX (SAN path, flows scatter, sparklines) get twins in
  `theme.css` (`svg text[fill="#1e1b2e"]`), made from the colours found in `src/**/*.tsx`.
- Canvas charts (uPlot, the flows scatter) are drawn by code: in dark they get
  `filter: invert(.9) hue-rotate(180deg)`, which keeps each series' hue and makes axis text light.
- Heatmap steps keep their colours; the "nothing" step becomes a quiet dark ground.
- No `color-mix()` or `light-dark()` (browser floor Chrome/Edge 109, Firefox ESR 115): only hex and rgba.
- Windows high contrast (forced colors) is unchanged: the system picks the colours, the canvas filter is
  off there, and the forced-colors rules in `styles.css` stay as they are.

Tests: `web/test/theme.test.ts` (twins, token agreement, text contrast of every rule that sets a colour
and a ground in dark, SAN path SVG text, the canvas filter maths), `web/theme_test.go` (dark token contrast,
forced colors).

## Wall screen

`/wall` is a kiosk page for a NOC TV (1920x1080, read from about 3 m). No menu, no header. It shows:

- five big tiles: **open problems** (the same count as the header pill and Home), **VMs slow**,
  **sources late** (late or failing), **fabric problems** (switch ports to look at, HBAs not logged in or
  not zoned, zones with an offline member, VMs on one fabric), **capacity runway** (the pool that fills
  first, from the 90-day trend);
- one large panel under them that lists the rows behind one tile, and moves to the next tile's panel every
  N seconds. The shown tile has a thick outline. Clicking a tile (or the arrow keys) jumps to its panel.

It reads the same APIs as Home (`/api/summary`, `/api/estate`, `/api/sources`, `/api/problems`,
`/api/expiries`, `/api/incidents`, `/api/fabric/health?maps=0`, `/api/capacity?window=90d`) and updates
itself every minute (capacity every 5 minutes). When the API does not answer it says so and keeps the last
numbers. A count that is not known shows `?` in grey, never a green 0.

URL parameters:

| Parameter | Default | What |
| --- | --- | --- |
| `cycle` | `30` | Seconds per panel, 10 to 600. `0` holds the first panel. |
| `panels` | all | Which tiles and panels, in order: `problems,slow,sources,fabric,capacity`. |
| `theme` | `dark` | `light` for a bright room. The wall never changes the stored choice. |

Example: `/wall?cycle=20&panels=problems,slow,capacity`.

With sign-in on, the TV's browser signs in once like any user (docs/signin.md).

## Assumptions

- A wall TV is 1920x1080 or larger; sizes scale with the window (vw/vh), so a 4K TV keeps the layout.
- 10 seconds is the shortest readable cycle; shorter values are raised to 10.
