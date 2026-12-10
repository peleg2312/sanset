# NetApp Console (formerly BlueXP) as a NetApp source

SANset can read a NetApp Console agent (Connector) in private or restricted mode on site. Source type `netapp`
(= `ontap-rest`), the agent's address, and either a token (`token_file` / `token_env`, sent as Bearer) or an account
(sent as Basic). Found on its own by `GET /occm/api/occm/system/about`.

## Calls (all hourly; the 5-minute cycle only re-emits)

| Call | What |
|---|---|
| `GET /occm/api/occm/system/about` | the agent's id (`occmId`, else `agentId`/`clientId`/`connectorId`), sent as `x-agent-id` on every call |
| `GET /occm/api/onprem/working-environments` | the on-premises clusters: `publicId`, cluster name (`ontapClusterProperties.clusterName`, else `name`), ONTAP version |
| `GET /occm/api/onprem/volumes?workingEnvironmentId=<publicId>` | per cluster: `name`, `svmName`, `size`, `usedSize`, `snapshotsUsedSize`, `maxGrowSize` (`{size, unit}`), `aggregateName`, `state`, `volumeType`, `autoSizeMode` |

Written as Harvest's `volume_labels`, `volume_size`, `volume_size_used`, `volume_snapshots_size_used`,
`volume_autosize_maximum_size`, with `sanset_source="console"` and the marker `kinds="inventory"`.

## What Console does not give

No LUNs (so no serials and no SAN path), no LUN maps or igroups, no FC LIFs or WWPNs, no latency or IOPS, no EMS
events, no node or aggregate numbers. So Console is used only for a cluster's volumes and space, and only when no
better source (the cluster itself, Unified Manager, Harvest) has them. `sanset probe` says this plainly.

## Assumptions a site probe must confirm

- Private-mode authentication: SANset sends a token as Bearer when one is set, else Basic. If the site's agent wants
  a token from its own identity service, put a long-lived token in the Secret (`token_file`).
- The about page field that holds the agent id.
- Units in `{size, unit}` (GB, TB, ... base 1024).
