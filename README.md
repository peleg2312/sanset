# SANset v1.0.9 upgrade file

`sanset-bundle-v1.0.9.tar.gz`, signed with the release key, upgrades from v1.0.0 or newer.
Code: main `f24a622` (PRs 268-286). Upload it in Settings > System.

New since v1.0.8 (this morning's site reports and the day hunt):
- PowerMax: FE port WWPNs on Unisphere 10.x (site showed all ports "not logged in"); 303/500/400 answers and a slow perf array handled; gap refill.
- NetApp: FC LIF template; excluded clusters/SVMs hidden everywhere; LUNs kept between reads; perf recheck.
- MDS: FI port-channels no longer counted as ISLs (site "ISL 19"); `show interface` read in any layout or as text ("counters answered but no port read"); slow switches carry unfinished reads to the next cycle; a dead switch is not "slow"; analytics check reads the running config too.
- Aria: stat key names per version (vDiskOIO, peaks found); VMs with no vCenter mapped by name; vCenters no longer mixed; 200 answers with errors caught.
- PowerFlex: 4.x sign-in; host sees volumes through its SDC mapping with any eui/naa spelling.
- kuparashit: more RDM forms. UCS: error 555 handled. OpenShift: CSI handles.
- Upgrade upload: checked first, resumable parts, real reason shown on failure.
- Open site questions now work either way (replica choice, write_url, FE id forms, AD forest found automatically, CN-only certificates, fabric sites).
- UI: short "Can I remove it" panel on the LUN page; fixes at 1280 px; port counts, neighbours sort, Impact Back, page text.

Split into 5 parts because GitHub refuses files over 100 MB.

```sh
git clone --depth 1 -b v1.0.9 https://github.com/peleg2312/sanset.git sanset-v1.0.9
cd sanset-v1.0.9
sha256sum -c PARTS.SHA256SUMS
cat sanset-bundle-v1.0.9.tar.gz.part* > sanset-bundle-v1.0.9.tar.gz
sha256sum -c SHA256SUMS
```

On Windows (cmd or PowerShell): `cmd /c copy /b sanset-bundle-v1.0.9.tar.gz.part00+sanset-bundle-v1.0.9.tar.gz.part01+sanset-bundle-v1.0.9.tar.gz.part02+sanset-bundle-v1.0.9.tar.gz.part03+sanset-bundle-v1.0.9.tar.gz.part04 sanset-bundle-v1.0.9.tar.gz`,
then `Get-FileHash sanset-bundle-v1.0.9.tar.gz` must match `c40b3b007f8ca88f172e60e2bdd6c9db87659e6e439cad8a66bb5f9d83d53fcb`.
