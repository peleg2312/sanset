// http:// or https:// for a source URL (Settings > Sources).

/** The scheme of a source URL: "http" only for an explicit http:// URL. */
export function urlScheme(u: string): "http" | "https" {
  return /^http:\/\//i.test(u.trim()) ? "http" : "https";
}

/** The URL with its scheme set; on MDS a default port follows the switch
 * (NX-API http 80, https 443), so the port is dropped when it was the
 * other default. */
export function withScheme(u: string, sc: "http" | "https", type = ""): string {
  let rest = u.trim().replace(/^https?:\/\//i, "");
  if (type === "mds") rest = rest.replace(sc === "http" ? /:443(\/?)$/ : /:80(\/?)$/, "$1");
  return `${sc}://${rest}`;
}
