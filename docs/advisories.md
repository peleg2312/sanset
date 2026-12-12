# Advisories, known bugs and end of support

CloudIQ, Cisco PSIRT and NetApp's advisory feed never reach the dark site. Someone on the connected side
builds a **signed pack**; an admin loads it on the **Advisories** page (Change and maintenance). SANset matches
every rule against the versions it already polls and says "6 of 24 PowerMax match DSA-2026-123 (fixed in
6079.225.0)" and "4 MDS on 8.4(2c): out of support since 2026-03". Critical hits show on Home and in the
morning brief (when the pack or a confirmed draft is new). MCP tool: `advisories`.

## The pack

A `.tar.gz` (or `.zip`) with:

| File | What |
|---|---|
| `pack.json` | Name, version (e.g. `2026-12-01`; a newer pack replaces an older one), who built it, the sha256 of every other file |
| `pack.sig` | ed25519 signature of `pack.json`: the same key and format as upgrade files (docs/upgrades.md) |
| `rules.json`, `rules/*.json` | Structured rules (below) |
| `eos.json`, `eos/*.json` | End-of-support rows: product, versions or models, `end_of_support` (YYYY-MM or YYYY-MM-DD), next step |
| `docs.json` + `docs/*.txt` | Advisories that come as text only (release notes, a PDF turned to text): id, title, vendor, product hint, file |

A rule:

```json
{"id": "DSA-2026-123", "kind": "advisory", "vendor": "Dell", "product": "powermax", "severity": "critical",
 "title": "...", "summary": "...", "link": "https://...",
 "affected": [{"from": "6079.0.0", "below": "6079.225.0"}], "fixed_in": ["6079.225.0"],
 "models": ["PowerMax 8500"], "features": ["srdf"], "workaround": "..."}
```

- `product`: powermax, powerflex, ontap, mds, ucs, esxi, hba. `kind`: advisory, bug, field_notice, compat
  (a compatibility row is a rule of kind compat).
- `affected`: ranges, each `from`/`to` (inclusive), `below` (exclusive) or `prefix` (a whole train, "8.4").
  `fixed_in`: the first fixed version of each train. A version is fixed at or past its own train's fix; a train
  with no fix listed is fixed only past the newest fix.
- Versions are written as SANset sees them: PowerMax **ucode** as Unisphere reports it (`6079.175.0`,
  `5978.711.711`), ONTAP `9.14.1P3`, NX-OS `9.3(2)`, PowerFlex `4.5.2.100`, ESXi `8.0.2` or `8.0 Update 2`.
- `features` (all must hold): srdf, snapvx, nvme, port_64g, port_32g, san_analytics, metro, compression. A
  feature SANset cannot see on a system makes the match **check** (look by hand), not affected.

The pack is kept in the `<release>-advisories` ConfigMap (all api pods read it; under 900 KiB: each text doc is
cut at 24 KiB). Packs signed by any other key, with a changed or extra file, or with a bad rule are refused whole.

## Building and signing (connected side)

```
sanset release keygen -out release            # once; the same key as upgrades, if you sign those
sanset advisory-pack sample -dir pack          # an example folder to start from
# edit pack/rules.json, eos.json, docs.json, docs/*.txt
sanset advisory-pack build -key release.key -dir pack -version 2026-12-01 -by gilad -out advisories-2026-12-01.tar.gz
sanset advisory-pack verify -keys release.pub advisories-2026-12-01.tar.gz
```

Carry the file in, then **Advisories > Load a newer pack** (admins: the same people who may change Settings).
The api trusts the keys in `advisories.trustedKeys` (Helm), usually the upgrade key:
`helm upgrade ... --reuse-values --set-file advisories.trustedKeys=/etc/sanset/release.pub`.

Sources to copy from: Dell Security Advisories (DSA) and PowerMax/PowerFlex release notes, Cisco PSIRT
advisories and field notices for MDS and UCS, NetApp security advisories (NTAP-...) and ONTAP bug pages,
VMware VMSAs, vendor end-of-life notices. Monthly is enough; rebuild when a critical one comes out.

## Text-only advisories: model drafts, admin confirms

For each doc in `docs.json`, **Draft a rule** sends the text to the site's model (`api.ai`) with a forced
`advisory_rule` tool and a strict schema. The model must quote the sentence that gives the versions; the page
shows whether the quote is really in the text. A draft is **never matched** until an admin confirms it
(as is, or edited as JSON); confirm re-validates the rule. Reject and Reset are kept per doc, and survive a newer
pack that still carries the doc. Without a model the admin writes the rule by hand on the same screen; the
structured rules work either way.

## What SANset can match

| Product | Version from | Features known |
|---|---|---|
| PowerMax | the topology's versions table (Unisphere array details, `ucode`); `sanset_powermax_array_info{model,ucode}` for the model and where the topology has none | SRDF (replication state), SnapVX |
| MDS | NX-OS from `show version`: the topology's versions table (what Switch inventory and Rollouts show), `sanset_source_info` where it has none | SAN Analytics, 64G/32G ports up (topology) |
| PowerFlex | the system's version (topology), else the gateway's | none |
| ONTAP | Harvest `node_labels{version}`, per node | none |
| UCS | UCS Central version only | none |
| ESXi | the build per host (kuparashit esx export, the Interop and Rollouts pages' field) | |
| HBA | the driver per host (kuparashit esx export); firmware is on the Interop page | |

One resolver (`advEstate`, internal/api/advisory_estate.go) answers every page that shows a version:
Advisories, Interop, Sources, the slow-drain page and the array header. The topology's versions table wins
over the pull series, so a switch has one NX-OS release on every page (UX audit F1, F2). Interop counts only
the systems its hosts use (one ONTAP cluster), Advisories every node: the coverage rows say which.

## Assumptions to check on site

- Unisphere 10.x `/sloprovisioning/symmetrix/{id}` returns `model` and `ucode` (true on 9.x/10.0; `sanset probe`
  lists both under Field checks).
- Harvest's `node_labels` carries a `version` label with the ONTAP release ("NetApp Release 9.14.1P3: ...").
  If not, ONTAP rules show every node as "no version".
- Who builds the pack on the connected side, and how often (roadmap C6 question).
- PowerFlex systems behind one gateway run the gateway's version (mixed versions per gateway are not told apart).
