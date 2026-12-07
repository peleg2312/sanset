import { useLocation } from "react-router-dom";
import { pageFor } from "./pages";

// One line under a page title that says what the page is for. Text lives in pages.ts.
export function Purpose({ text }: { text?: string }) {
  const { pathname } = useLocation();
  const t = text ?? pageFor(pathname)?.purpose;
  return t ? <p className="purpose">{t}</p> : null;
}
