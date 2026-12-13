// Light, dark or auto (follows the system), an icon button in the header that opens a small menu
// (components/HeaderPop.tsx). Kept in this browser (theme.ts).
import { setThemeChoice, useTheme, type ThemeChoice } from "../theme";
import { Check, HeaderPop } from "./HeaderPop";

const glyph: Record<ThemeChoice, string> = {
  light: "M12 4V2 M12 22v-2 M4 12H2 M22 12h-2 M5.6 5.6 4.2 4.2 M19.8 19.8l-1.4-1.4 M5.6 18.4l-1.4 1.4 M19.8 4.2l-1.4 1.4 M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8z",
  dark: "M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5z",
  auto: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18z M12 3v18 M12 3a9 9 0 0 1 0 18z",
};
export const ThemeGlyph = ({ c }: { c: ThemeChoice }) => <svg className="ic" viewBox="0 0 24 24" aria-hidden="true"><path d={glyph[c]} /></svg>;

/** The three choices as menu rows: used in the theme menu, and in the user menu on narrow windows. */
export function ThemeRows({ onPick }: { onPick?: () => void }) {
  const { choice, theme } = useTheme();
  const rows: [ThemeChoice, string, string][] = [
    ["auto", "Auto", `Follows this computer (${theme} now)`],
    ["light", "Light", ""],
    ["dark", "Dark", ""],
  ];
  return <>
    {rows.map(([c, label, sub]) => (
      <button key={c} type="button" role="menuitemradio" aria-checked={choice === c} data-item={label} className="hpop-row"
        onClick={() => { setThemeChoice(c); onPick?.(); }}>
        <Check on={choice === c} />
        <ThemeGlyph c={c} />
        <span className="hpop-l"><b>{label}</b>{sub && <small>{sub}</small>}</span>
      </button>
    ))}
  </>;
}

export function ThemeMenu() {
  const { choice, theme } = useTheme();
  const tip = choice === "auto" ? `Theme: follows the system (${theme} now)` : `Theme: ${choice}`;
  return (
    <HeaderPop id="theme" className="theme-pick" label={tip} button={<ThemeGlyph c={choice} />}>
      {(close) => <>
        <div className="hpop-h" aria-hidden="true">Theme</div>
        <ThemeRows onPick={() => close()} />
      </>}
    </HeaderPop>
  );
}
