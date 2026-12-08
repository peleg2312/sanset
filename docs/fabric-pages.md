# Fabric and maintenance pages

- `/fabric`: every polled MDS switch with ports up, logins, how many are ESXi
  HBAs, whether its zoneset is read, and when the inventory was taken.
- `/fabric/{switch}`: ports, state, speed, VSAN and every WWPN logged in on
  each, named by ESXi host where it is a known HBA, flagged when in no zone.
- `/impact?kind=...&value=...`: "what breaks if I take this down". Kinds:
  `switch`, `port` (`switch/fc1/5`), `fabric`, `fi` (`domain/A`), `host`
  (`vc/name`), `arrayport` (`array/FA-2D:4` or a target WWPN, also NetApp
  LIFs) and `director` (`array/1D`). An unknown name is a 404.
  For every VM, each device it uses is reached over one lane per HBA
  (`vm_paths`). A lane is cut when its HBA, host or FI goes, when the switch
  port it logs in on goes, or when every array port zoned with the HBA that
  serves the device goes (the same targets the VM page shows). So a switch
  reboot also cuts hosts on other switches whose array ports sit on it.
  A VM **loses access** when some device loses every lane, and **loses
  redundancy** when it keeps one. PowerFlex lanes go over IP (one row, WWPN
  ""): only a host reboot takes them down. At full scale a whole-fabric
  answer takes about 0.3 s.

Not covered: ISL transit switches (a switch only in the middle of a lane is
not seen), and per-flow I/O (needs MDS SAN analytics).
