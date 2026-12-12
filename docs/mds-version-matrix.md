# MDS NX-API JSON key matrix (per release), b1-mds-json, 2026-12-09

Legend: **V** = verified from a Cisco source or a real switch answer (URL given); **A** = SANset assumption, not seen;
**R** = how SANset reads it now (branch hunt/b1-mds-json). "single row" = a ROW_x with one row is an object, not an array
(stated by Cisco for every table below; SANset's `walk` accepts both everywhere).

Sources:
- [C85] Cisco MDS 9000 NX-API Reference, Release 8.5(1) and earlier: https://developer.cisco.com/docs/cisco-mds-9000-series-nx-api-reference-release-8-5-1/ (pages: zoning, port-channel, device-alias, flogi, interface)
- [C94] Cisco MDS 9000 NX-API Reference, Release 9.4(x): https://developer.cisco.com/cisco-mds-9000-series-nx-api-reference/latest/ (pages: zoning, topology, interface)
- [C92]/[C93] same reference for 9.2(x)/9.3(x) exist: https://developer.cisco.com/docs/cisco-mds-9000-series-nx-api-reference-release-9-2-x/ (not read page by page)
- [SDK] Cisco-SAN mdssdk (Cisco's own MDS Python SDK, NX-API keys per release in nxapikeys/*.py): https://github.com/Cisco-SAN/mdssdk/tree/master/mdssdk/nxapikeys
- [HV] NetApp Harvest Cisco collector test data = REAL switch answers: MDS 9132T NX-OS 9.4(3), MDS 9148V 9.4(5):
  https://github.com/NetApp/harvest/tree/main/cmd/collectors/cisco/plugins (networkinterface/optic/environment/fcneighbor testdata)
- Pages that could not be read: the "show zoneset active" section of the zoning page (page text cut before it, both 8.5(1) and 9.4(x));
  "show interface counters detailed", "show version", "show inventory", "show vsan", "show license usage" pages (not found / not readable).
  developer.cisco.com is a JS site: read through WebFetch only, no raw download.

## show interface
| | 8.x (C85) | 9.4 (C94 + HV real 9.4(3)/9.4(5)) | R |
|---|---|---|---|
| layout | `TABLE_interface` is an ARRAY of `{ROW_interface:[...]}` groups (fc group, Ethernet group) next to `TABLE_interface_fcip/_ipstorage/_iscsi/_mgmt/_sup` objects (V C85) | `TABLE_interface:{ROW_interface:[...]}` object (V HV) + `TABLE_interface_sup`, `TABLE_interface_mgmt` | walk: both |
| name | `interface` "fc1/1", "port-channel1", "fcip1", "sup-fc0", "mgmt0", "Ethernet1/1", "iscsi1/1", "IPStorage1/1" (V) | same | FCPort: fc*, port-channel*, san-port-channel*, vfc*; sup-fc0/mgmt0/Ethernet skipped |
| state | `oper_port_state` "up"/"down"/"trunking" (V); mgmt/sup use `status` | same; `port_down_reason` "Not all VSANs UP on the trunk" on a trunking TE port (V HV) | Up(): up or trunking |
| mode/speed | `oper_mode` "F"/"TE"; `oper_speed` "8 Gbps" (string with unit), absent when down; `admin_speed` "auto max 64 Gbps" | same | SpeedBits reads "64 Gbps" |
| vsan | `port_vsan` number (V) | number | |
| description | absent in C85 sample | `description` string; spaces → value carries its own quotes `"\"tape-lib01 Tape01\""` (V HV) | not used; raw tab/backslash repaired (json_repaired) |
| counters | `rx_bytes`,`tx_bytes`,`rx_frames`,`tx_frames`, `rx_invalid_crc`, `rx/tx_error_frames`, `rx/tx_discard_frames`, `rx/tx_rate_bytes_ps` numbers (V) | same, but **`rx_invalid_crc` is a STRING "0"**; `oper_txbbcredit`/`oper_rxbbcredit` strings (V HV) | num() accepts strings |
| congestion | not in C85 sample | **in plain show interface**: `txwait`, `rxwait` (9.4(5) only, not 9.4(3)), `tx_credit_loss`, `tx_timeout_discards`, `tx_b2b_credit_to_zero`, `rx_b2b_credit_to_zero`, `txwait_percent_1s/1m/1hr/72hr`, `rxwait_vl3_percent_*`, `rx_link_faliures` (Cisco typo) (V HV) | fuzzy keys; **fixed: tx_b2b_credit_to_zero now feeds tx_credit_zero** (was missed) |
| nested | — | `Transceiver_Info{serial_num, cisco_pid, temperature "42.16 C", tx_power "0.86 dBm", rx_power}` inside each fc row (V HV) | flattened into Fields (harmless); could feed optics without the hourly transceiver call (NEXT) |

## show flogi database
| | all releases (V C85 flogi page; V HV 9.4(5)) | R |
|---|---|---|
| layout | `TABLE_flogi_entry/ROW_flogi_entry[]{interface, vsan (number), fcid "0x410000", port_name, node_name, device_alias_for_pwwn (optional)}` + **`total_no_of_flogi`** number | ParseFLOGI; **new: count checked (FLOGITotal)** |
| quirks | `interface` can be `sup-fc0`; `show flogi database fcid X` gives ROW as object; NPIV: many rows on one port (HV: 3 on fc1/5) | kept (FCNS-vs-FLOGI health compares with it) |
| text | "Total number of flogi = N." | FLOGITotal reads it too |

## show fcns database (detail)
V HV 9.4(5): `TABLE_fcns_vsan/ROW_fcns_vsan[]{vsan_id, TABLE_fcns_database/ROW_fcns_database{fcid, pwwn, nwwn, vendor (may be JSON null), device_alias, port_type, fabric_port_wwn, connected_interface, switch_name, switch_ip, symbolic_port_name, symbolic_node_name, TABLE_fc4_types_fc4_features/ROW_..{fc4_types, fc4_features}}}`.
Quirk: one ROW_fcns_vsan PER ENTRY (vsan_id repeated). R: health parseFCNS takes fcid rows with the vsan from the row or its parent: fine. `null` values read as "".

## Zoning
| | 8.5(1) / 9.4 Cisco (V C85, C94) | SANset assumption before (A) | R now |
|---|---|---|---|
| show zone active | `TABLE_zone_active/ROW_zone_active[]{name, vsan, TABLE_zone_member/ROW_zone_member{online_fcid ("" when offline), type, wwn, dev_alias, intf_fc, intf_port_ch (INTEGER), fcid, symnodename, ipaddr}}`, `dev_type` | — | read (isZone: name + TABLE_*member*) |
| show zone / pending | `TABLE_zone/ROW_zone{name, vsan, attribute_group_name, TABLE_zone_attribute/ROW_zone_attribute{attribute_type, attribute_qos_priority}, TABLE_zone_member}`; zone with no members has NO TABLE_zone_member | — | attribute rows ignored |
| show zoneset active | **section not readable** on either reference page. mdssdk reads `TABLE_zoneset/ROW_zoneset[name]` and `TABLE_zone/ROW_zone[name]` (V SDK zoneset.py, zonekeys NAME="name", VSAN_ID="vsan") | `zoneset_name`, `zoneset_vsan_id`, `zone_name`, `zone_vsan_id` | both; **fixed: zoneset name from `name`** (was empty) |
| member types | pwwn, fwwn, interface (`wwn` = SWITCH wwn, `intf_fc` or `intf_port_ch`), fcid, device-alias, ip-address, symbolic-nodename, domain-id, fcalias (V C94 parameter table; SDK zonekeys VALID_MEMBERS) | | |
| fcalias member | `{fcalias_name, fcalias_vsan_id, TABLE_fcalias_member/ROW_fcalias_member{fcalias_member_type, fcalias_wwn, fcalias_intf_fc, fcalias_dev_alias}}` (V SDK fcaliaskeys.py, zone.py) | not handled: the interface member's swwn became a pWWN member, the alias row a blank unresolved ref, device-alias inside lost | **fixed (memberRow)** |
| site 9.4 "other keys" (docs/mds.md) | not identified; text fallback stays. New: zones read with zero members at all → printed zoneset asked (problem zone_members_unread) | | |

## show device-alias database
V C85: `TABLE_device_alias_database/ROW_device_alias_database[]{dev_alias_name, pwwn}` + `number_of_entries` (V SDK devicealias.py). R: fine.
`show device-alias status` keys differ by release per SDK (`fabric_distribution` with 8.4(0)/8.4(2) placeholders: SDK itself unsure).

## show port-channel database
V C85 port-channel page: `TABLE_port_channel_database/ROW_port_channel_database[]{interface "port-channel5" (no space), admin_channel_mode, last_membership_update, total_ports (int), total_oper_ports (int), first_operational_port, TABLE_port_channel_member/ROW_port_channel_member{port, state}}`; no members → no member table; member may be **`fcip1`**.
`... detail`: `TABLE_port_channel_member_detail/ROW_..{port, channel_mode, status, mode, local_wwn, peer_wwn, port_up_time}`.
A (SANset fixture): TABLE_port_channel/ROW_port_channel{port_channel, TABLE_member/ROW_member{port, port_status}}. R: both; **fixed: fcip members kept** (were dropped).

## show topology
V C94: `TABLE_topology_vsan/ROW_topology_vsan[]{id (VSAN, integer), TABLE_topology/ROW_topology{interface, peer_domain "0xaa(170)", peer_interface, peer_ip_address, peer_switch_name}}`; no peer WWN. V SDK topologykeys (VSAN_ID="id").
A: vsan_id. **Fixed: VSAN read from `id` of the parent row** (was 0 for every ISL).

## show interface transceiver details
V HV real 9.4(3)/9.4(5): `TABLE_interface_trans/ROW_interface_trans[]{**interface_sfp** "fc1/1", TABLE_calib/ROW_calib{sfp "sfp is present", name, partnum, serialnum, nominal_bitrate, supported_speeds, cisco_product_id, TABLE_calibration/ROW_calibration/TABLE_detail/ROW_detail{temperature "42.19 C", temp_alrm_hi/lo, temp_warn_hi/lo, voltage "3.28 V", current "7.20 mA", tx_pwr "0.85 dBm", tx_pwr_alrm_hi/lo, tx_pwr_warn_hi/lo, rx_pwr, rx_pwr_alrm_hi/lo, rx_pwr_warn_hi/lo, tx_faults}}}`.
SDK (older) reads `TABLE_calib/ROW_calib`, keys `sfp, name, partnum, temperature, voltage, current, tx_pwr, rx_pwr`. Third-party fixture shows `interface_sfp` too.
**This is the 9.4 "other keys" of docs/mds.md: the parser looked for `interface`.** Fixed: JSON read (saves one text call per 9.4 switch per hour).

## show environment
V HV real 9.4(3)/9.4(5): `powersup{voltage_level, TABLE_ps_info/ROW_ps_info{psnum (number), model, watts, amps, status "Ok"}, TABLE_mod_pow_info/ROW_mod_pow_info{num, model, modstatus "Powered-Up"}, power_summary{...}}`, `TABLE_clock_info/ROW_clock_info{name, model, status "NotSupported"}`, `fandetails{TABLE_faninfo/ROW_faninfo{fanname, fanmodel, fanhwver, fanstatus "Ok", fandirection, fanspeed}, fan_filter_status}`, `TABLE_temp_info/ROW_temp_info{mod, sensor "Intake1  (s1)", major_thres, minor_thres, cur_temp, alarm_status}` (numbers as strings).
A (SANset fixture/sim): `TABLE_tempinfo`, `tempmod`, `majthres`, `minthres`, `curtemp`, `ps_status`. **Fixed: major_thres/minor_thres read; non-numeric cur_temp skipped (was 0 °C).**

## show inventory / show module / show vsan / show version / show license usage
- inventory: `TABLE_inv/ROW_inv{name, desc, productid, vendorid, serialnum}` (V SDK inventorykeys + switch_utility). R fine.
- module: `TABLE_modinfo/ROW_modinfo{mod|modinf, ports, modtype, model, status}`, `TABLE_modwwninfo/ROW_modwwninfo{modwwn, sw, hw}`, `TABLE_modmacinfo{serialnum}` (V SDK modulekeys; Nexus samples). R fine.
- vsan: `TABLE_vsan/ROW_vsan{vsan, name, state, interop_mode, load_balancing, operational_state}` (V SDK vsankeys). R fine.
- version: `sys_ver_str` (8.x), `kickstart_ver_str`, `isan_file_name`, `chassis_id`, `kern_uptm_days/hrs/mins/secs`, `rr_usecs`, `rr_ctime` (V SDK versionkeys); `nxos_ver_str` on 9.x (A, Nexus). SDK takes `split()[0]` of the version string (may carry a suffix).
- license usage: `TABLE_lic_usage/ROW_lic_usage{feature_name, install_status "Yes"/"No", lic_count " 16", status, expiry, comments}` (V only from a Nexus 1000V answer; MDS A). **Fixed: install_status read.**

## Per-release differences that are confirmed
- 8.x C85 sample: TABLE_interface as an array of groups; 9.4 real: object. (walk covers both.)
- 9.4(5) adds `rxwait` to show interface; 9.4(3) has txwait but not rxwait. (HV)
- 9.4: transceiver rows keyed `interface_sfp`. (HV) Earlier releases: unknown (no capture).
- 9.4: show environment temperature keys `cur_temp/major_thres/minor_thres` under TABLE_temp_info. (HV)
- Everything else above was the same in 8.5(1) and 9.4(x) references where both were readable.

## Link resets, FEC, DIRL (round 2, 2026-12-12, A = assumed)
- `show interface counters detailed`: OLS/NOS/LRR, link failure, sync/signal loss, FEC corrected/uncorrected keys are not documented per release (A). Matched loosely (`linkcounters.go`): 9.2 style `rx_ols`/`tx_lrr`/`link_failures`/`fec_corrected_blocks`; 9.4 style `input_ols`/`output_nos`/`rx_link_faliures`/`loss_of_sync`/`rx_fec_corrected_blks`. Check with `sanset probe`.
- `show fpm ingress-rate-limit status` (8.5(1)+): `TABLE_interface_ingress_rate/ROW_interface_ingress_rate{interface, ingress_rate_perc "90.0000", ingress_type static|dynamic, prev_action, time}` + `dirl_configuration{recovery_rate_perc, reduction_rate_perc}` (V Cisco NX-API fpm page). Text form parsed too. Not asked below 8.5(1).
