Synthetic NX-API bodies in the layout of the Cisco MDS 9000 NX-API reference
(show interface, show flogi database). The zoneset and counters-detailed
layouts are assumed and must be checked against `sanset probe` output on site.
No real switch data.

The switch health fixtures (system_resources, system_internal_flash, cores,
cfs_lock, zone_status, fcns_local, module, creditmon, and the uptime keys in
show_version) are assumed layouts, built from NX-OS CLI columns; check them
with `sanset probe` on site (docs/switch-health.md).

zoneset.json member rows follow the NX-API reference for "show zone active"
(type, wwn, fcid, online_fcid, dev_alias, intf_fc, intf_port_ch): an interface
member carries the SWITCH WWN in "wwn". device_alias.json follows the reference
for "show device-alias database" (dev_alias_name, pwwn). wwn_switch.txt is the
CLI line of "show wwn switch" (read as text).

port_channel_database.json is an assumed layout for "show port-channel database"
(TABLE_port_channel / ROW_port_channel with port_channel, TABLE_member /
ROW_member with port and port_status), built from the CLI columns. The parser
picks rows by the keys they carry; check the real keys with `sanset probe`
(docs/portchannel.md).

topology.json, inventory.json, environment.json, license_usage.json and
vsan.json are assumed layouts for "show topology", "show inventory", "show
environment", "show license usage" and "show vsan" (docs/fabric-map.md),
built from the CLI columns. The parsers pick rows by the keys they carry;
check the real keys with `sanset probe` on site.
