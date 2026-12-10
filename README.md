# SANset v1.0.7 upgrade file

`sanset-bundle-v1.0.7.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `7e9dd10` (full test tier green). Upload it in Settings > System.

New since v1.0.6 (the whole night source hunt, about 230 fixes; details in docs/night-report.md on main):
- PowerMax: Unisphere lists are paged and only page 1 was read (likely the missing NAAs and front-end ports); per-device numbers read; slow reads shrink their window instead of failing every cycle.
- NetApp via Harvest: works with older Harvest (no LUN serial before 26.02, older IOPS and latency names) and says which extra template is missing.
- PowerFlex: 5.x states, deleted volumes, NVMe hosts, "map to all SDCs" volumes never "safe to remove".
- MDS: wrong password held 15 min (no AD/TACACS lockout), NX-API session renewed before NX-OS ends it, 9.4 optics and credit keys, utilisation on FC data rate, Switch health no longer blank most of the day.
- UCS Central: sessions no longer leak to the 32 cap; HTML or empty answers are errors; lost domains kept as stale.
- Aria, kuparashit, OpenShift: a vCenter cut short in a download keeps its last items (RDMs were becoming reclaim candidates); OpenShift username/password sign-in; dead clusters show as failing.
- Every source: one odd item never fails it; sign-in failures pause (no account lockout); every failure says why in the log, probe and Settings > Sources (working / half working / late / failing / paused).
- Metrics and UI: VictoriaMetrics 429 writes retried; pages say "not readable" instead of green zeros when metrics are down; lists never crash on an empty site.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.7 https://github.com/peleg2312/sanset.git sanset-v1.0.7
cd sanset-v1.0.7
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.7.tar.gz.part* > sanset-bundle-v1.0.7.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.7.tar.gz.part00+sanset-bundle-v1.0.7.tar.gz.part01+sanset-bundle-v1.0.7.tar.gz.part02+sanset-bundle-v1.0.7.tar.gz.part03+sanset-bundle-v1.0.7.tar.gz.part04 sanset-bundle-v1.0.7.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.7.tar.gz` must match `c408e44e90ebab8c75d9193377e404c3e595e9fbe92291617527405a41a16ae0`.
