# Both fabrics on one MDS switch (fabric per VSAN)

Most sites give every MDS switch one fabric: everything on a fabric A switch
is fabric A. Some run fabric A and fabric B on the **same** switch, one VSAN
each (for example VSAN 10 = fabric A, VSAN 20 = fabric B). SANset handles
every mix: switches in one fabric, switches that carry both, or both kinds
at one site.

## How SANset decides a VSAN's fabric

The topology build (internal/topology/vsanfabric.go) decides each VSAN of
each switch. The first answer wins:

| Order | From | Notes |
|---|---|---|
| 1 | `mds.vsan_fabrics` in the switch's source (Settings > Sources: Fabric "Auto", VSAN fabrics `10=A 20=B`) | always wins |
| 2 | the switch's `mds.fabric`, when the switch has at most one VSAN with logins | one VSAN can't carry two fabrics |
| 3 | UCS: the FI side (A/B) of the vHBAs logged in on that VSAN | at least 4 in 5 must agree, so one miscabled vHBA does not flip a VSAN |
| 4 | the same VSAN number on other switches of the same site | only on a switch with no fabric set, and only when they all agree |
| 5 | the VSAN name (`VSAN_A_PROD`, `FAB-B`, `SAN_B`) | a lone A or B in the name |
| 6 | the switch's `mds.fabric` | a switch with prod and dev VSANs in one fabric stays one fabric |
| 7 | a switch with exactly two host VSANs, one decided: the other is the other fabric | |

Nothing found: the VSAN has no fabric, as a switch without a fabric always
had (paths uncoloured, one-fabric checks "unknown").

So for a switch that carries both fabrics, set Fabric to **Auto** and the
VSAN fabrics empty: with UCS Central (or the same VSANs on one-fabric
switches) SANset finds them. Set them only if a VSAN shows the wrong fabric.

## What changes for a switch that carries both

- `switches.fabric` is `A+B`; `switch_fabrics` has one row per fabric of
  each switch; `vsan_fabrics` says how each VSAN was decided; `port_fabrics`
  gives each port of such a switch its fabric (its logins' VSAN, else the
  port VSAN, else the VSANs up on its trunk; port-channel members follow
  their channel). These tables came without a schema bump: readers check
  they exist (`switchFabricsSQL`, `portFabricSQL`).
- Logins, zones, FCIDs, fcaliases and smart zoning are per VSAN, so per
  fabric. The device-alias database is the switch's, so it serves both.
- "Fabric A down" (impact, survivors, pair sweep) takes only fabric A's
  VSAN on that switch, not the whole switch. "Switch down" takes both, and
  the hosts on it lose access.
- Flow and path latency rows take the fabric of their VSAN, whatever the
  metric's `fabric` label says.
- Checks: `switch_two_fabrics` (info) names each such switch and how its
  VSANs were decided; `host_fabrics_one_switch` (warn) lists hosts whose
  fabric A and B both run through one switch: they look redundant, but one
  switch reboot cuts them off.

## Simulator

`sansim -mds-dual mixed` merges every third switch pair (mds-ab02, -ab05,
...) into one switch: the fabric B twin's ports move to modules 21+ in VSAN
20, its zoneset and device-aliases come along (array aliases get `_b`), and
its VSANs are named PROD_10 / PROD_20 so the name tells nothing. `all`
merges every pair. `TestMDSDualFabric` checks that every answer but the
switch-box ones is the same as with two switches; `TestMDSDualFabricDetect`
covers detection without UCS (peers, config, nothing).
