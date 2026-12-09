# SANset v1.0.6 upgrade file

`sanset-bundle-v1.0.6.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `4a6c584`. Upload it in Settings > System.

New since v1.0.5:
- PowerMax: a slow StorageGroup performance read no longer makes every cycle partial, and NAAs come in on the first cycle (inventory reads one array at a time, saves as it goes, asks smaller windows after a timeout).
- PowerMax front-end ports read in every Unisphere 10.x shape, with a classic-API fallback; NetApp FC LIFs read under other label names, and the probe says when SANset's FC LIF template is missing from your Harvest (NetApp front-end ports need it).
- Every source keeps going when one item is odd (text numbers, "N/A", null, NaN, odd WWN forms, missing fields): the item is left out and named in Settings > Sources and in sanset probe. Covers Aria, Unisphere, Harvest, MDS, UCS Central, OpenShift, kuparashit, PowerFlex.
- Expired sessions mid-cycle log in again (Aria, UCS Central); Aria paging fixed; Unisphere: one offline or unregistered array no longer stops the others.
- VictoriaMetrics: partial answers are errors (no "idle"/"safe to remove" from part of the data); writes split when a proxy caps the size.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.6 https://github.com/peleg2312/sanset.git sanset-v1.0.6
cd sanset-v1.0.6
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.6.tar.gz.part* > sanset-bundle-v1.0.6.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.6.tar.gz.part00+sanset-bundle-v1.0.6.tar.gz.part01+sanset-bundle-v1.0.6.tar.gz.part02+sanset-bundle-v1.0.6.tar.gz.part03+sanset-bundle-v1.0.6.tar.gz.part04 sanset-bundle-v1.0.6.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.6.tar.gz` must match `b342f79234be548dc08d649ad867dd97f6863279f994b28a5c844b04714b2591`.
