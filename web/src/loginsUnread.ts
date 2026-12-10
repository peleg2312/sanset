// Whether a switch's login table was read (kept free of imports so node tests load it).
/** The switch's login table was not read: an NPV-mode MDS refuses FLOGI and zoning, so "0 logins" there means unknown, not empty. */
export const loginsUnread = (s: { ZonesRead: boolean; Logins: number; PortsUp: number; FlogiState?: string }) =>
  s.FlogiState ? s.FlogiState !== "read" : !s.ZonesRead && s.Logins === 0 && s.PortsUp > 0;
/** "logins not read: npv" when the collector said how FLOGI went, else the guess. */
export const loginsUnreadWhy = (s: { FlogiState?: string; FlogiWhy?: string }) =>
  s.FlogiState ? `logins not read: ${s.FlogiState}${s.FlogiWhy ? ` (${s.FlogiWhy})` : ""}` : LOGINS_NOTE;
export const LOGINS_NOTE = "This switch refused its login (FLOGI) and zoning commands (NPV mode?): its servers log in on the core switch";

