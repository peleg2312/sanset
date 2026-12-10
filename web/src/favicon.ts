// The tab icon gets a red dot while there are open problems, so a background tab shows it
// (the title already starts with "(N)"). Drawn from the same SVG as the static icon; no network.
import svg from "./icons/favicon.svg?raw";

const dot = '<circle cx="25" cy="7" r="6.5" fill="#cf3f1c" stroke="#ffffff" stroke-width="1.6"/></svg>';
const url = (s: string) => `data:image/svg+xml,${encodeURIComponent(s)}`;
let shown: boolean | null = null;

export function setProblemDot(on: boolean) {
  if (on === shown) return;
  shown = on;
  const links = document.querySelectorAll<HTMLLinkElement>('link[rel="icon"]');
  links.forEach((l) => {
    if (!l.dataset.orig) l.dataset.orig = l.href;
    // Browsers pick the SVG when they can; the PNGs stay plain for the rest.
    if (l.type === "image/svg+xml") l.href = on ? url(svg.trim().replace(/<\/svg>\s*$/, dot)) : l.dataset.orig;
  });
}
