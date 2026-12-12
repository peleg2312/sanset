# Cisco team: new "why is this VM slow / at risk" causes (MDS 9000 NX-OS 8.4-9.4, UCS FI / UCS Central)

Checked against existing-causes.md, docs/checks.md, metrics.txt and the code (internal/api/diagnose*.go,
internal/sources/mds, internal/topology/checks.go). Site facts used: no ISLs, every MDS port-channel goes to a
UCS FI, smart zoning with fcalias, mixed releases 8.2 to 9.4(2a) on site (docs/mds.md site probe).
Best first. Load: 5 of 14 need nothing new; 5 add a field or command to a call already made; 2 need a new
(daily or hourly) command.

---

## 1. fab-path-aborts (slow)
- problem: The switch sees I/Os on one host-to-array path end in an abort (ABTS) or a failed exchange. The host waits
  out the SCSI timeout and retries, so the VM stalls for seconds while the 5-minute average latency looks only a little higher.
- signal: SAN Analytics path errors (aborts + failures) on one of the VM's paths: 5 or more in 15 min, or 1/min or more,
  with the other paths of the same HBA and LUN at 0. Name the path (HBA, MDS port, array port). Checked after
  fab-crc / fab-credit-loss / fab-timeout-drops (those explain it); without them this names the path. Different
  from path-dead-events (needs syslog, path already dead) and host-queue-full (array answered BUSY).
  Today the series is stored and shown on Path latency, but no cause reads it.
- data: EXISTING `sanset_mds_path_errors_total` (aborts + failures, ITL read every 15 min, 8.3(1)+).
- verdict: "I/Os are being aborted on the path HBA …ab12 → mds-a1 fc3/14 → PowerMax 1D:4 (12 in 15 min); the other paths are clean."
- fix: Read CRC/FEC and optics at both ends of that path; check the array port's logs; if only one host, check its HBA driver (fnic/nfnic).
- source: https://www.cisco.com/c/en/us/support/docs/storage-networking/fiber-channel/214516-faq-fnic-aborts.html ;
  https://www.cisco.com/c/en/us/td/docs/switches/datacenter/mds9000/sw/8_x/config/san_analytics/cisco-mds9000-san-analytics-telemetry-streaming-config-guide-8x/flow-metrics-appendix.html

## 2. fab-timeout-drops (slow)
- problem: The switch throws away frames it could not send within the congestion-drop timeout (500 ms default) or
  the no-credit-drop timeout; every dropped frame turns into a SCSI timeout and retry on the host (fnic: 60-120 s recovery).
- signal: Timeout discards on the VM's host-side or array-side port: 1 or more in the last hour (bad at 50 in an hour,
  Cisco's edge sample threshold). Names the port and the direction: on the FI uplink port = the FI/host is the slow
  drain; on the array port = the array port. Ranked above fab-slow-drain-*: TxWait says "slow", discards say "lost".
  Today shown as a check ("Timeout discards, 24 h") on the port item, but no cause code is ever set.
- data: EXISTING `sanset_mds_port_timeout_discards_total`.
- verdict: "mds-a2 fc1/7 (uplink of FI ucs-03-A) dropped 37 frames in the last hour after 500 ms waiting: I/Os of this VM time out and are retried."
- fix: Find the slow drain on that port (Congestion page); consider lowering the edge congestion-drop / adding no-credit-drop, DIRL or FPIN.
- source: https://www3-realm.cisco.com/en/US/prod/collateral/ps4159/ps6409/ps12970/white_paper_c11-729444.html ;
  https://cisco.com/c/en/us/td/docs/dcn/whitepapers/monitoring-and-alerting-in-san-fabric-with-mds9000-and-ndfc.html

## 3. fab-dirl-active (slow)
- problem: DIRL (NX-OS 8.5(1)+) is rate-limiting the switch port. With no ISLs every such port toward a host is an
  FI F-port-channel, so DIRL slows EVERY server behind that FI, not just the slow one; the VMs see higher latency
  while TxWait looks clean (DIRL removed the symptom).
- signal: `show fpm ingress-rate-limit status`: the VM's host-side port (or its port-channel) has `ingress_rate_perc`
  below 100 now or in the last hour. Different from fab-slow-drain-host (TxWait) and the Protection page (config only).
  Also `show fpm congested-device database local` names the device the switch judged congested (`detect_type`
  slow-drain / over-utilization) and when.
- data: SAME-CALL: add `show fpm ingress-rate-limit status` to the 5-min joined NX-API counter call (small table,
  only rate-limited ports listed); `show fpm congested-device database local` in the hourly inventory call.
  Refused on releases before 8.5(1) (ask again daily, as for other commands). No new session.
- verdict: "mds-a1 is rate-limiting port-channel 12 (FI ucs-03-A) to 40 % since 10:05 (DIRL): every host on that FI is slowed, including this one."
- fix: Find the congested device behind the FI (Congestion, flows on that port) and fix it; exclude the FI uplink from DIRL (`fpm dirl exclude`) if DIRL on shared NPV ports hurts more than it helps.
- source: https://developer.cisco.com/cisco-mds-9000-series-nx-api-reference/latest/fpm ;
  https://blogs.cisco.com/datacenter/san-congestion-innovation-with-cisco-dirl/ ;
  https://cisco.com/c/en/us/products/collateral/storage-networking/q-and-a-c67-2437929.html

## 4. fab-write-host-delay (slow)
- problem: Large writes are slow because the host side is slow to send the data after the array said "ready"
  (XFER_RDY), not because the array is slow; DAL looks fine so today it lands on fab-between or host-guest without a reason.
- signal: VM writes slow; on its paths write host delay per write sequence >= 50 % of write ECT and >= 1 ms, write DAL
  normal. Mirror rule "array asks slowly for data" (write array delay >= 50 % of write ECT) points to the array (refines
  pmax-write-pending / na-*). Cisco: high ECT with normal DAL is "not a storage array issue"; check host delay.
  Stored and shown on Path latency, not used in any cause.
- data: EXISTING `sanset_mds_path_write_host_delay_us_total`, `_write_array_delay_us_total`, `_write_seqs_total`
  (field set 0, NX-OS 9.2(2)+; Cisco says the metric comes from the 64G analytics engine: check on site which modules fill it).
- verdict: "Writes wait on the host side: after the array asks for data, the host takes 3.1 ms to send it (path HBA …ab12, FI ucs-03-A)."
- fix: Check RxWait/TxWait on the FI uplink and the host HBA; host CPU or driver; large-block writers on the same HBA.
- source: https://blogs.cisco.com/datacenter/cisco-mds-64g-san-analytics-architecture-evolution ;
  https://www.ciscolive.com/c/dam/r/ciscolive/global-event/docs/2023/pdf/BRKDCN-3645.pdf (slides 18, 24, 27)

## 5. fab-link-reset (slow)
- problem: A link (FI uplink member or array port) re-initializes: OLS/NOS/LR/LRR primitives. In-flight frames are
  lost and I/Os abort, but the port is back up within a second, so the 5-minute up/down poll (portFlap) never sees it.
- signal: OLS, NOS, LRR in/out increasing by 2 or more in an hour on the VM's ports, with credit loss 0 (credit-loss LRs
  are fab-credit-loss). Cisco sample: link-loss/sync-loss/signal-loss rising 5, LR rising 5 per minute poll.
- data: SAME-CALL: `show interface counters detailed` already returns them (text parser already maps `ols`, `lrr`,
  `nos`; JSON keys need the site capture); export `sanset_mds_port_{rx,tx}_{ols,nos,lrr}_total` and link-failure /
  sync-loss / signal-loss counts if present.
- verdict: "mds-b1 fc2/9 (array port PowerMax 2D:8) re-initialized 6 times in the last hour; each reset aborts in-flight I/O."
- fix: Optics/cable at both ends (Optics page); array port logs; replace SFP.
- source: https://cisco.com/c/en/us/td/docs/dcn/whitepapers/monitoring-and-alerting-in-san-fabric-with-mds9000-and-ndfc.html ;
  https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-nx-os-san-os-software/226524-understanding-mds-congestion-counters.html

## 6. fab-scsi-reservation (slow)
- problem: The array answers RESERVATION CONFLICT: SCSI-2 reservations (MSCS/WSFC RDMs, old non-ATS VMFS locking,
  a backup proxy holding a reservation) make other hosts' I/O to that LUN retry.
- signal: Per ITL `read/write_io_scsi_reservation_conflict_count` rising on any of the VM's LUNs (10 or more in 15 min).
  Not seen by any current cause (needs syslog sense decoding otherwise).
- data: SAME-CALL: add `read_io_scsi_reservation_conflict_count,write_io_scsi_reservation_conflict_count` to the
  15-min ITL query (names confirmed for the IT views; check the ITL view on site, drop from the set if refused).
- verdict: "LUN …4A1F of this VM gets reservation conflicts (42 in 15 min) on host esx-117: another host holds a SCSI-2 reservation."
- fix: Find the holder (cluster RDM, backup proxy); check ATS is on for the datastore; MSCS on PRDM with correct path policy.
- source: https://www.cisco.com/c/en/us/td/docs/switches/datacenter/mds9000/sw/8_x/config/san_analytics/cisco-mds9000-san-analytics-telemetry-streaming-config-guide-8x/flow-metrics-appendix.html

## 7. fab-target-busy (slow)
- problem: Same cause as host-queue-full (array answers BUSY / QUEUE FULL) but seen by the switch, so it works with
  syslog off and names the array port that answers it.
- signal: Per ITL `*_scsi_busy_count + *_scsi_queue_full_count` 10 or more in 15 min on the VM's paths. Use as a second
  source for host-queue-full (same code, or this code when syslog is off); adds which array port says BUSY.
- data: SAME-CALL: four more fields in the 15-min ITL query (with #6, one change).
- verdict: "PowerMax port 1D:4 answers QUEUE FULL to this VM's LUN (85 in 15 min): ESXi halves its queue."
- fix: As host-queue-full: spread hosts over more array ports, lower per-host queue depth, check the port's busy %.
- source: same appendix as #6.

## 8. fi-nfnic-path-storm (risk)
- problem: On UCS, fabric instability (a bad SFP, a flapping port) sends RSCN storms; the nfnic driver re-logs targets
  with new target IDs and ESXi builds thousands of ghost paths: APD, PSOD, very slow rescans (Cisco bug CSCwt85731).
- signal: A host's path count per LUN above (zoned targets x 1) for its HBAs, or the host's total paths 2x its cluster
  peers' median (today mp_paths_uneven only flags FEWER paths). Worse when an MDS port on its path had link resets or
  CRC in the last 24 h.
- data: EXISTING kuparashit multipath records (paths per device) + zoning (targets zoned per HBA).
- verdict: "Host esx-117 has 3,400 paths, its peers ~260: ghost paths from a target-ID storm (nfnic). Its VMs may hit APD."
- fix: Shut the faulty MDS port; nfnic 5.0.0.50+ and UCS 6.0.1e+; reboot hosts with inflated path counts in a window.
- source: https://knowledge.broadcom.com/external/article/436399/esxi-host-path-inflation-target-id-storm.html

## 9. fab-fec-degrading (risk)
- problem: On 32G/64G links (FEC mandatory) a weakening optic or dirty connector first shows as FEC-corrected blocks;
  when FEC can no longer correct, CRC errors and aborts start.
- signal: FEC corrected blocks per hour 10x the port's 7-day median and over 1,000/h, or any uncorrected blocks; CRC
  still under the fab-crc level. Different from fab-crc (after the fact) and optics "dropping" (light level only).
- data: SAME-CALL: `show interface counters detailed` (fec corrected / uncorrected blocks); export two counters.
- verdict: "Link mds-a1 fc4/3 (FI ucs-07-A uplink) corrects 25x more FEC blocks than usual: the optic or cable is degrading; CRC errors come next."
- fix: Clean/replace the optic or patch cable in a window before it fails.
- source: https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-fabricware-software/212910-troubleshoot-small-form-factor-pluggable.html ;
  https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-nx-os-san-os-software/226524-understanding-mds-congestion-counters.html

## 10. fab-login-scale (risk)
- problem: Each FI F-port-channel carries the FLOGI/FDISC of every vHBA in its UCS domain. Cisco verifies 256 logins
  per port (rejects past 512), 2,000 per 32G/64G module and 4,000-8,000 per 9700 switch; past them new hosts
  (or hosts after an FI reboot) fail to log in.
- signal: logins on one port or port-channel >= 200 (warn) / 256 (bad); per module >= 80 % of its limit; per switch
  >= 80 %. The VM is "at risk" when its host's FI uplink is over the limit (next FI reboot may not log it back in).
- data: EXISTING `fabric_logins` per switch/port, `switch_ports` (module from port name), switch model (hardware read).
  Limits table per model from the config-limits guide.
- verdict: "Port-channel 12 on mds-a1 holds 301 logins (Cisco verified 256): hosts of FI ucs-03-A may fail to log back in after a reboot."
- fix: Split the domain over more port-channels/modules or move FI uplinks to another module.
- source: https://www.cisco.com/c/en/us/td/docs/dcn/mds9000/sw/9x/configuration/configuration-limits/cisco-mds-9000-nx-os-configuration-limits-9x.html

## 11. fab-zone-tcam (risk)
- problem: Hard-zoning entries live in TCAM per forwarding engine (about 5,500 zone entries per engine on 32G
  modules). Smart zoning saves entries, but many hosts on few FI port-channels concentrate them on one engine; when
  full, logins fail, ports go error-disabled or the switch falls back to soft zoning.
- signal: ZONING region use >= 80 % of its total on any engine of the VM's switch (bad at 90 %).
- data: NEW-CALL: `show system internal acl tcam-usage` (text), once a day in the health call slot (1 command per
  switch per day, ~10-50 KB). Count per engine from config limits as a fallback estimate from zones x logins.
- verdict: "Forwarding engine 3 on mds-a1 (FI uplinks of 6 UCS domains) has 91 % of its zoning TCAM used: the next zone change may fail."
- fix: Move FI port-channels to other modules/engines; remove stale zones; keep smart zoning.
- source: https://dell.com/support/kbdoc/en-us/000064407/cisco-ports-go-into-error-disabled-state-immediately ;
  https://www.cisco.com/c/en/us/td/docs/dcn/mds9000/sw/9x/configuration/configuration-limits/cisco-mds-9000-nx-os-configuration-limits-9x.html

## 12. fi-uplink-low-speed (risk)
- problem: An FI uplink negotiated below what both ends can run (16G SFP in a 32G port, speed hard-set, 8G fill
  pattern issues), so the lane has half the bandwidth and hits fi-uplink-busy at half the load.
- signal: UCS `operSpeed` < `maxSpeed` (and the MDS port supports more), or MDS port speed of an FI uplink lower than
  the other FI uplinks of the same domain or fabric. hba_speed_mismatch checks only per host, not the FI lane.
- data: EXISTING `sanset_ucs_fc_uplink_speed_gbps`, `ucs_uplink_info` (maxSpeed, xcvrType), `switch_ports.speed`.
- verdict: "FI ucs-03-A uplink 1/3 runs at 16G (port and switch can do 32G): this lane has half the bandwidth of its peers."
- fix: Replace the SFP with a 32G one, set speed auto on both ends.
- source: https://www.cisco.com/c/en/us/support/docs/servers-unified-computing/ucs-6200-series-fabric-interconnects/221920-troubleshoot-common-issues-faced-during.html

## 13. fi-pc-not-formed (risk)
- problem: The FI SAN port-channel is configured but did not form on the MDS (bug CSCwn74098: newer MDS OUI 0x70a983
  unknown to the FI; or VSAN/trunk mismatch). Members run as single links: no aggregated failover; one link loss drops
  the vHBAs pinned to it.
- signal: UCS has `fabricFcSanPc` with members, but on the MDS those member ports are up as single F ports (not in
  `show port-channel database`), or MDS logs OLS on them. Today fi-uplink-down counts members down, not "never bundled".
- data: EXISTING ucs_pcs (UCS) + MDS port-channel membership (hourly).
- verdict: "FI ucs-03-A's SAN port-channel 10 is not formed on mds-a1: its 4 uplinks run alone; losing one drops the hosts pinned to it."
- fix: On each FI, add the MDS OUI to the OUI pool (Dell KB steps), or fix VSAN/trunk config; re-check the port-channel.
- source: https://www.dell.com/support/kbdoc/zh-tw/000291922/ (Dell KB 000291922, CSCwn74098)

## 14. fab-zone-activation (slow, short)
- problem: A zoneset activation/commit causes RSCNs and, on some releases, name-server answers that make targets log
  out zoned hosts (CSCvw75655, fixed 8.4(2c)); hosts lose paths for a moment.
- signal: VM latency spike or dead paths within 10 min after `%ZONE-2-ZS_CHANGE_ACTIVATION` on its fabric; flag hard
  if the switch runs below 8.4(2c) and the zoneset uses shared-db (`zoneset capability active mode shared-db`).
- data: EXISTING (syslog event already filtered in docs/events.md; release from show version; config copy).
- verdict: "Zoneset activated on fabric A at 14:02; this VM's paths dropped 30 s later."
- fix: Upgrade off affected releases; `no zoneset capability active mode shared-db vsan N` per Cisco; activate in windows.
- source: https://dell.com/support/kbdoc/000181952/cisco-mds-switch-hosts-lose-a-path-to-vplex-front-end-fe-ports-on-a-zone-activation

---

## Rejected
- Min/max ECT, DAL, I/O size, inter-I/O gap from SAN Analytics: these are lifetime min/max since the flow started;
  SANset never sends `clear`/`differential` (on purpose), so they cannot be read per window. Average I/O size
  already comes from bytes/ios.
- Buffer credits per speed and distance: no ISLs; F ports to FIs are short links. Not a cause here.
- Port-group / line-card oversubscription: current MDS 32G/64G modules and 9148T/9396T/9124V run all ports at line
  rate. Too rare here to be worth a rule.
- ISL congestion, congestion isolation, ER_RDY: no ISLs (already noted in slow-drain-protection.md).
- FPIN sent by the switch to hosts: Protection page already covers configuration; PowerMax 10.5 FPIN already read.
  Per-device FPIN counts (`show fpm fpin`) add little beyond #3.
- OBFL TxWait history: congestion before polling started, not a live cause (congestion.md lists it).
- RSCN counts (`show rscn statistics`): per-VSAN totals, no host link; the harm it causes shows as #8/#14.
- FLOGI churn: a rebooting host logs in/out normally; repeated churn is already seen as dead paths and flap notes.
- Slowport-monitor events: TxWait at 2.5 µs resolution already covers it.
- VSAN load-balancing src-dst-id: already a hint in fi-pc-imbalance.
- SFP power drift, CRC, credit loss, TxWait/RxWait, port-channel imbalance, FI uplink errors/faults/busy: already
  causes (fab-crc, fab-credit-loss, fab-slow-drain-*, fab-rxwait-host, fi-*), and optics "dropping".
- Analytics flow scale limit (20k-100k ITLs): loss of visibility, not a VM cause (already `analytics_rows_capped`).
