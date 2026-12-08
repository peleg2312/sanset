// Pure helpers for the array and switch pages (no React, no fetch), so node tests can import them.

const q = (p: Record<string, string>) => `?${new URLSearchParams(p).toString()}`;

/** The LUN list for one storage group or volume, exact: a bare volume name also matches
 *  the same name in another SVM ("svm_b/vol1") or a longer one ("vol10"). */
export function unitLunsHref(platform: string, array: string, id: string): string {
  if (platform === "powermax") return `/luns${q({ group: `${array}/${id}` })}`;
  if (platform === "powerflex") return `/luns${q({ pfvolume: `${array}/${id}` })}`;
  return `/luns${q({ array, q: `${id}/` })}`; // ONTAP: "svm/volume/" prefixes its LUN paths
}

type Sw = { Name: string; Fabric: string; Site?: string };

/** The other switches of this switch's fabric. Each site has its own fabrics A and B
 *  (docs/sites.md), so a switch at another site is never an ISL peer. */
export function fabricPeers<T extends Sw>(all: T[], me: Sw): T[] {
  return all.filter((s) => s.Fabric === me.Fabric && s.Name !== me.Name && (s.Site ?? "") === (me.Site ?? ""));
}
