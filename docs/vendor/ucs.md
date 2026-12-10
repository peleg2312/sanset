# UCS Central 2.0-2.1 and UCS Manager: classes and endpoints SANset reads

Source for class existence: ucscsdk 0.9.0.10 and ucsmsdk 0.9.27 (PyPI, `mometa/`): every class below exists in both
SDKs except `computeSystem` (Central only). ucscsdk posts to `/xmlIM/<dme>` (default `central-mgr`; `resource-mgr`,
`operation-mgr` in its utilities; the enum of fault services lists stats-mgr, policy-mgr and others) with one session
cookie; ucsmsdk posts to `/nuova`. The exact errorCode/text for an unknown class is NOT in either SDK; the code matches
code 103 and the words "unknown class", "no such class", "class not found", "invalid/unsupported class", "classId", plus
404/405/501, a redirect not followed (303 without Location) and a non-XML answer. To confirm on site with `sanset probe`.

| Class | Used for | Central | Manager | If missing/refused |
|---|---|---|---|---|
| computeSystem | domains | yes | no | Central: required, other data managers tried first |
| extpolClient | registration state | yes | yes | domain state unknown, one line |
| adaptorHostFcIf | vHBAs (Central) | yes | yes | lsServer + vnicFc (already) |
| lsServer, vnicFc | vHBAs (Manager, fallback) | yes | yes | Manager: source error |
| fcPIo | FC uplinks | yes | yes | absent: `fabricFcSanEp` (state only); refused: last read kept |
| fabricFcSanPcEp, fabricFcSanPc | port-channels | yes | yes | left out, last read kept |
| dcxVc (transport=fc) | vHBA pinning | yes (often empty) | yes | left out |
| fcStats, fcErrStats | counters | often none in 2.x | yes | left out (5 min cycle) |
| faultInst (dn wildcard) | faults | yes | yes | left out |

Alternatives (`internal/sources/ucs/classes.go`): on UCS Central a class that is "not here" at the configured
endpoint is asked of `/xmlIM/resource-mgr`, `operation-mgr`, `stats-mgr`, `policy-mgr` with the same cookie; the
endpoint that answered (or "absent everywhere") is remembered per server for 1 hour and forgotten on the first failure.
A login endpoint that is 404/405/501/not XML falls back to `/xmlIM/central-mgr` (Central) or `/nuova` (Manager).
An absent optional class gives one plain line per inventory read and never fails the source.

## vHBA WWPN: every form, in order (ucsmsdk 0.9.27 and ucscsdk 0.9.0.10 mometa, identical)

| Class.attribute | Values | Used as |
|---|---|---|
| adaptorHostFcIf.wwn | WWPN or `0` (read-only, what the adaptor logs in with) | Central first choice |
| vnicFc.addr | WWPN, `derived` (pool, not assigned) or `0` | Manager first choice; Central 2nd |
| vnicFcIf.initiator | WWPN or `0` (child `fc-x/if-vsan`, read-only) | last choice |
| vnicFc.switchId / adaptorHostFcIf.switchId | A, B (any case) | FI side; the other class fills it when one is empty |

Values are normalised (case, no colons, `0x`, `fc.node:port`); `0`, `derived`, `pending`, `N/A`, all-zero are "not
readable" and the next class is tried (vnicFc, vnicFcIf and, in Manager, adaptorHostFcIf are read once per hourly read,
only when some vHBA needs it). When none gives a WWPN the vHBA is kept with `wwpn: ""` and keyed by service profile +
vHBA name + FI side (one plain line: "N vHBAs have no readable WWPN in any UCS class"). Unassociated profiles stay out.
