# Fabric and maintenance pages

- `/fabric`: every polled MDS switch with ports up, logins, how many are ESXi
  HBAs, whether its zoneset is read, and when the inventory was taken.
- `/fabric/{switch}`: ports, state, speed, VSAN and every WWPN logged in on
  each, named by ESXi host where it is a known HBA, flagged when in no zone.
- `/impact?kind=switch|port|fabric|host&value=...`: "what breaks if I take
  this down". For every VM, each device it uses is reached over one lane per
  HBA (`vm_paths`). A lane is lost when its HBA logs in through the element
  (`wwpn_hop`), or when the element is the VM's host. A VM **loses access**
  when some device loses every lane, and **loses redundancy** when it keeps at
  least one. Lanes on HBAs that no polled switch reports are counted but not
  judged. At full scale a whole-fabric answer takes about 0.3 s.

Not covered yet: fabric interconnects (the kuparashit `fi` field is per host,
not per HBA; UCS Central will give the per-vHBA FI), array ports going down
(needs the array port WWNs from Unisphere), and per-flow I/O (needs MDS SAN
analytics).
