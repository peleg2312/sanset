import uPlot from "uplot";

// uPlot's default time axis is US 12-hour ("3pm", "12/12/26"). SANset shows 24-hour times and
// "12 Dec" dates everywhere, so every chart is made with UPlot24, which rewrites uPlot's date
// templates. A chart that sets its own fmtDate or axis values keeps them.
export function tpl24(tpl: string): string {
  return tpl
    .replace(/\{h\}:\{mm\}:\{ss\}\{aa\}/g, "{HH}:{mm}:{ss}")
    .replace(/\{h\}:\{mm\}\{aa\}/g, "{HH}:{mm}")
    .replace(/\{h\}\{aa\}/g, "{HH}:00")
    .replace(/\{h\}/g, "{HH}")
    .replace(/\s*\{a+\}|\s*\{A+\}/g, "")
    .replace(/\{M\}\/\{D\}\/\{YY\}/g, "{D} {MMM} {YY}")
    .replace(/\{M\}\/\{D\}/g, "{D} {MMM}");
}

export const fmtDate24 = (tpl: string) => uPlot.fmtDate(tpl24(tpl));

export class UPlot24 extends uPlot {
  constructor(opts: uPlot.Options, data: uPlot.AlignedData, target?: ConstructorParameters<typeof uPlot>[2]) {
    super({ fmtDate: fmtDate24, ...opts }, data, target);
  }
}
