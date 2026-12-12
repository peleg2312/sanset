// Light, dark or auto (follows the system), next to the user menu in the header. Kept in this browser (theme.ts).
// Drawn as a small icon; the real <select> lies over it, invisible, so the keyboard, screen readers and the
// native list work as before.
import { parseChoice, setThemeChoice, useTheme } from "../theme";

const glyph: Record<string, string> = {
  light: "M12 4V2 M12 22v-2 M4 12H2 M22 12h-2 M5.6 5.6 4.2 4.2 M19.8 19.8l-1.4-1.4 M5.6 18.4l-1.4 1.4 M19.8 4.2l-1.4 1.4 M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8z",
  dark: "M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5z",
  auto: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18z M12 3v18 M12 3a9 9 0 0 1 0 18z",
};
const name = { auto: "Auto theme", light: "Light theme", dark: "Dark theme" };

export function ThemeMenu() {
  const { choice, theme } = useTheme();
  const tip = choice === "auto" ? `Theme: follows the system (${theme} now)` : `Theme: ${choice}`;
  return (
    <label className="theme-pick" title={tip}>
      <svg className="ic" viewBox="0 0 24 24" aria-hidden="true"><path d={glyph[choice]} /></svg>
      <span className="sr-only">Theme</span>
      <select className="sel" value={choice} onChange={(e) => setThemeChoice(parseChoice(e.target.value))} aria-label={`Theme (${name[choice]})`}>
        <option value="auto">Auto theme</option>
        <option value="light">Light</option>
        <option value="dark">Dark</option>
      </select>
    </label>
  );
}
