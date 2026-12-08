import { useLocation } from "react-router-dom";
import { pageFor } from "./pages";
import { useSite } from "../site";
import { everySiteNote } from "../sitescope";

// One line under a page title that says what the page is for. Text lives in pages.ts.
// everySite: the page does not follow the site picker yet; with a site picked it says so.
export function Purpose({ text, everySite }: { text?: string; everySite?: boolean }) {
  const { pathname } = useLocation();
  const t = text ?? pageFor(pathname)?.purpose;
  return (
    <>
      {t ? <p className="purpose">{t}</p> : null}
      {everySite && <EverySite />}
    </>
  );
}

export function EverySite() {
  const { site } = useSite();
  const n = everySiteNote(site);
  return n ? <p className="purpose note">{n}</p> : null;
}
