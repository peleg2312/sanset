# Port-channel members

"show interface" lists a port-channel and its member ports as separate interfaces and does not say which
member belongs to which channel. SANset reads the membership from each MDS switch with
`show port-channel database` and uses it for one peer outlier, the switch page and the impact ISL count.

## Read

- One more command in the **hourly** inventory call (`show flogi database`, zones, version): no extra NX-API
  call, so the per-switch budget and the 25 s stagger (docs/source-load.md) do not change. Read-only (`show`).
- Refused by a release (the joined call stops, or the command answers an error): the cycle does not fail, the
  last membership read is kept, and the command is left out for 24 hours (like the device-alias database).
- Stored in the switch inventory JSON (`port_channels`) and in the topology table `port_channel_members`
  (switch, channel, member, state). No schema bump: a snapshot built before it has no table; the API checks
  and says "members not read yet" instead of failing.
- Code: `internal/sources/mds/portchannel.go` (tolerant parser), `internal/topology/portchannel.go`.

## Used by

- **Peer outlier `pc-member`** (`GET /api/outliers`, MCP `peer_outliers`, Home's "Odd one out"): the members of
  one port-channel are peers; value = the member's switch-port utilisation, 15 min average. Stands out at 2x the
  other members' median, over 20% of line rate, robust z 3.5 (floor 5% spread). Two- and three-member channels:
  3x every other member while they stay under 20%. Rule: `analysis.PCMemberRule`.
- **Fabric switch page**: a "Port-channels" panel with each channel's members and state; the uneven one is marked.
- **Impact** (switch down): member ports (TE like their channel) are no longer counted as extra ISL ports.
- The what-if ISL capacity rows (batch 2, PR 148) were not on main when this was built: they do not use the
  member count yet.

## Demo and sansim

Every ISL port-channel has four 32G members on module 16 (`fc16/1-4` for port-channel1, `fc16/5-8` for 2).
Demo: the only ISLs are the pair mds-b-01/mds-b-02 (docs/demo.md); on its port-channel1 the first member runs
at about 66% while the others are at 7%, seen from both ends (`Estate.PCUneven` names mds-b-02's). sansim: the same on port-channel1 of the first switch (`Estate.UnevenPortChannel`).

## Counters and speed

NX-OS reports a port-channel's counters as the sum of its members' and fills no speed on its row; the collector
sets the speed to the sum of the members that are up (`fillPortChannelSpeed`). SANset reads the channel's own
series for its chart and busy %, and sums physical ports only (never a channel and its members) for the switch,
FI and fabric totals (docs/fabric-pages.md, Aggregates). The demo builds the channel's series from its members'.

## Assumptions to check on site

`sanset probe` lists the keys in its field check (`mds:show port-channel database`) and notes the count of
channels and members. The fixture layout (`internal/sources/mds/testdata/port_channel_database.json`) is assumed.

- Rows: `TABLE_port_channel` / `ROW_port_channel`; the channel named in `port_channel` (also accepted:
  `port-channel`, `interface`, `pc_name`, a bare number under a port-channel key, `san-port-channel N`).
- Members: `TABLE_member` / `ROW_member` with `port` (also `member`, `interface`, `if_name`), or one string of
  port names under `members`.
- Member state in `port_status` (also `status`, `state`, `port-flag`); `up *` (first operational port) reads as up.
- Channel names match the names in `show interface` after lower-casing and removing spaces (`port-channel10`).
- `show port-channel database` is allowed for the read-only (network-operator) role.
