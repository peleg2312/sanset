// Light, dark or auto (follows the system), next to the user menu in the header. Kept in this browser (theme.ts).
import { parseChoice, setThemeChoice, useTheme } from "../theme";

export function ThemeMenu() {
  const { choice, theme } = useTheme();
  return (
    <label className="theme-pick" title={choice === "auto" ? `Follows the system (${theme} now)` : "Colour theme for this browser"}>
      <span className="sr-only">Theme</span>
      <select className="sel" value={choice} onChange={(e) => setThemeChoice(parseChoice(e.target.value))} aria-label="Theme">
        <option value="auto">Auto theme</option>
        <option value="light">Light</option>
        <option value="dark">Dark</option>
      </select>
    </label>
  );
}
