import { Link } from "react-router-dom";
import { enc, num } from "../api";
import { fpinTypeText, type FPINResp } from "../data/fpin";
import { fmtDateTime } from "../format";

/**
 * FPIN notices the PowerMax arrays logged (Unisphere 10.5 REST, docs/powermax-105.md): the fabric told the
 * array that a port is congested, has a bad link or dropped frames. Shown with or without syslog.
 */
export function ArrayFPIN({ r }: { r: FPINResp }) {
  return (
    <section className="pn fadein" aria-label="FPIN notices from the arrays">
      <div className="ph">
        <h2>FPIN notices from the arrays<span className="count">{num(r.RowsN)}</span></h2>
        <span className="note">Unisphere 10.5 REST · {r.Read} array{r.Read === 1 ? "" : "s"} offer them · last {r.Since}</span>
      </div>
      {r.Error && <p className="note warn pad">{r.Error}</p>}
      {r.Rows.length === 0 ? (
        <p className="note pad">{r.Help ?? `No FPIN notices in the last ${r.Since}.`}</p>
      ) : (
        <div className="scroll">
          <table className="ev-tbl evp-tbl">
            <thead><tr><th>About</th><th>Type</th><th className="r">Notices</th><th>Switch port</th><th>Array port</th><th>Last</th></tr></thead>
            <tbody>
              {r.Rows.map((x, i) => (
                <tr key={i} title={`Detected by switch port ${x.DetectingWWN || "not named"}`}>
                  <td>{x.Host ? <Link to={`/hosts/${enc(x.VC ?? "")}/${enc(x.Host)}`}>{x.Host}</Link> : <span className="mono">{x.WWN}</span>}{x.Host && <span className="sub mono">{x.WWN}</span>}</td>
                  <td className={x.Type === "congestion" || x.Type === "peer-congestion" ? "warn" : undefined}>{fpinTypeText[x.Type] ?? x.Type}</td>
                  <td className="r">{num(x.Count)}</td>
                  <td className="mono">{x.Switch ? <Link to={`/fabric/${enc(x.Switch)}?port=${enc(x.SwitchPort ?? "")}`}>{x.Switch} {x.SwitchPort}</Link> : "—"}</td>
                  <td className="mono">{x.Array} {x.Port}</td>
                  <td>{fmtDateTime(x.Last)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
