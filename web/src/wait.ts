// How long Ask has been waiting for an answer: "12 s", then "1 min 05 s".
export function waitText(s: number): string {
  if (s < 60) return `${s} s`;
  return `${Math.floor(s / 60)} min ${String(s % 60).padStart(2, "0")} s`;
}
