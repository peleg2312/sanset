# Fabric and maintenance pages

- `/fabric`: every polled MDS switch with ports up, logins, how many are ESXi
  HBAs, whether its zoneset is read, and when the inventory was taken.
- `/fabric/{switch}`: the one place for an MDS switch. Header KPIs (ports up,
  logins, ESXi HBAs, ports to look at, optics to look at, congestion ports,
  health checks, SAN flows); a problem KPI opens its tab. Tabs (`?tab=`, default
  ports): Ports (port map and every port with who is logged in: ESXi host, array
  port or WWPN, flagged when in no zone), ISLs (E/TE ports and port-channels;
  the far switch only when the fabric has one other switch, as SANset reads no
  ISL peers; plus this switch's "spreading" congestion rows), Optics (every optic,
  problems first), Congestion, SAN flows, Health (the switch health checks) and
  Changes. `?port=` (map click) shows a port card above the tabs: state, speed,
  VSAN, logins, its optic, its congestion, live check and impact.
  The `/fabric` Switches table counts optics, congestion ports and health per
  switch (one fetch each), each linking to that switch's tab.
- `/fabric` problem ports: flapping (over 2 up/down changes in the last hour,
  "down N of last 12 polls"), down, errors, slow drain, busy, not zoned. Busy
  and slow drain use the congestion page's rule, so their counts match its
  culprits. A port with nothing logged in now names its last login from the
  change history, marked "(last seen)". A VM's diagnosis names a flapping port
  on its paths, or where its logged-out HBA was last seen.
- `/impact?kind=...&value=...`: "what breaks if I take this down". Kinds:
  `switch`, `port` (`switch/fc1/5`), `fabric`, `fi` (`domain/A`), `host`
  (`vc/name`), `arrayport` (`array/FA-2D:4` or a target WWPN, also NetApp
  LIFs) and `director` (`array/1D`). An unknown name is a 404.
  For every VM, each device it uses is reached over one lane per HBA
  (`vm_paths`). A lane is cut when its HBA, host or FI goes, when the switch
  port it logs in on goes, or when every array port zoned with the HBA that
  serves the device goes (the same targets the VM page shows). So a switch
  reboot also cuts hosts on other switches whose array ports sit on it.
  PowerMax port groups: only the array ports of the device's masking view
  port group count (the views of the device's storage groups whose
  initiator group holds the HBA; every view of those groups when none does
  or initiators were not read). A host zoned to four FA ports whose port
  group has two loses access when those two go. Zoned ports outside the
  port group carry none of the device's I/O; an HBA with none left in it has
  no lane. Without masking data for the device (array not read, older
  saved inventory, device in no known view) the lane is judged by zoning
  alone as before, counted in `ByZoning`, and `ByZoningNote` says so on the
  Impact page and in the change plan check.
  A VM **loses access** when some device loses every lane, and **loses
  redundancy** when it keeps one. PowerFlex lanes go over IP (one row, WWPN
  ""): only a host reboot takes them down. At full scale a whole-fabric
  answer takes about 0.3 s.
- PowerFlex kinds: `sds` (`system/sds`), `pfpd` (`system/PD`) and `pfpool`
  (`system/pool`) take down one SDS (for a domain or pool: the one holding
  most). `pfgateway` (`system`) is the gateway or MDM. Rules in docs/powerflex.md.

Transit: a lane is placed by where its two ends log in. SANset reads no FSPF
routes or ISL peers, so it does not know which ISLs a lane crosses. When a
switch (or ISL port) taken down has E/TE ports, and some host HBA on that
fabric reaches its array ports on another switch with neither end on it, the
answer says "Check first: transit lanes are not counted" with that HBA count
(`Transit` in the answer; the change plan says "check"). If every lane has an
end on the switch, nothing can pass through unseen and no warning shows.
Modelling routes would need `show fspf internal route` or `show topology` per
switch; not read today.

Not covered: per-flow I/O (needs MDS SAN analytics).
