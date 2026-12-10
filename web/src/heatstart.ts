// Heatmap on a fresh estate: when no row has a number in the first cells of the window, the data is
// younger than the window shown. Says where the history starts, so empty cells read as "not there yet".

/** First cell time (unix seconds) with a number in any row; null when the window is full from its first cells (under 2 empty leading cells) or has no number at all. */
export function historyStart(cells: number[], rows: { Latency: (number | null)[]; IOPS?: (number | null)[] }[]): number | null {
  let first = -1;
  for (let i = 0; i < cells.length && first < 0; i++) {
    if (rows.some((r) => r.Latency[i] != null || r.IOPS?.[i] != null)) first = i;
  }
  return first >= 2 ? cells[first] : null;
}
