package sim

// The release each switch reports in "show version" when -mds-releases is
// set, so the Sources page and the switch inventory show the mix the site
// runs (before, every switch said 9.4(1) whatever its release). NX-OS 8.x
// names the release sys_ver_str (and kickstart_ver_str), 9.x nxos_ver_str
// (docs/mds.md; Nexus NX-API show version layout, not checked on an 8.x MDS).

var releaseVersions = map[string]string{"9.4": "9.4(2a)", "9.2": "9.2(2)", "8.4": "8.4(2c)", "8.2": "8.2(1)"}

// releaseVersion is switch i's NX-OS version under -mds-releases, or "".
func (e *Estate) releaseVersion(i int) string {
	if e.MDSReleases == "" {
		return ""
	}
	return releaseVersions[e.mdsRelease(i)]
}

// sysVerKeys renames nxos_ver_str to the 8.x keys.
func sysVerKeys(body any) any {
	m, ok := body.(map[string]any)
	if !ok {
		return body
	}
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		if k == "nxos_ver_str" {
			out["sys_ver_str"], out["kickstart_ver_str"] = v, v
			continue
		}
		out[k] = v
	}
	return out
}
