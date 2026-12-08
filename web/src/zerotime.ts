// A Go time.Time that was never set is sent as "0001-01-01T00:00:00Z" and reads "Jan 1 00:00".
export function setTime(t: string | null | undefined): t is string {
  return !!t && !t.startsWith("0001-");
}
