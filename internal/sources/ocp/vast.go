package ocp

import (
	"path"
	"strings"
)

// VASTRef is what a VAST CSI PV says about the VAST object behind it.
//
// Two drivers (github.com/vast-data/vast-csi):
//   - csi.vastdata.com (NFS, also SMB in newer releases): every PV gets a
//     directory <root_export>/<volume name> with a quota on it; 2.5+ also a
//     view of its own on that path.
//   - block.csi.vastdata.com (NVMe/TCP, 2.6+): every PV is a VAST block
//     volume in a subsystem view; the PV carries its NGUID and volume id.
//
// The volume handle is "<volume name>" or "<volume name>@<cluster>" (2.5+,
// several clusters behind one driver). volumeAttributes by release:
//
//	2.0      none (the root export lived in the controller's X_CSI_NFS_EXPORT);
//	         PVs migrated to 2.1 gain export_path, root_export, vip_pool_name
//	2.1-2.4  root_export, vip_pool_name, mount_options (+ view_policy)
//	2.5+     root_export, view_policy, protocol, vip_pool_name or vip_pool_fqdn,
//	         volume_name, quota_id, view_id, tenant_id
//	block    subsystem, transport_type, nguid, volume_id, tenant_name,
//	         subsystem_nqn, volume_name, vip_pool_name or vip_pool_fqdn
//
// Keys are read in snake_case and camelCase, any case; the storage class's
// parameters fill what the PV lacks (root_export, vip_pool_name, subsystem).
type VASTRef struct {
	Kind       string `json:"kind"`                  // file or block
	Cluster    string `json:"cluster,omitempty"`     // from the handle "@<cluster>" (2.5+)
	Path       string `json:"path,omitempty"`        // file: the PV's directory on VAST
	Root       string `json:"root,omitempty"`        // file: root_export
	Volume     string `json:"volume,omitempty"`      // the VAST volume or directory name
	VolumeID   string `json:"volume_id,omitempty"`   // block: VAST volume id
	NGUID      string `json:"nguid,omitempty"`       // block: lower-case hex
	QuotaID    string `json:"quota_id,omitempty"`    // file 2.5+
	ViewID     string `json:"view_id,omitempty"`     // file 2.5+
	Tenant     string `json:"tenant,omitempty"`      // name (block) or id (file)
	VIPPool    string `json:"vip_pool,omitempty"`    // VIP pool name or FQDN
	Subsystem  string `json:"subsystem,omitempty"`   // block: subsystem view name
	Protocol   string `json:"protocol,omitempty"`    // nfs, nfs4, smb; tcp/rdma for block
	ViewPolicy string `json:"view_policy,omitempty"` // file
}

// vastAttr reads an attribute under any of its spellings.
func vastAttr(attrs map[string]string, names ...string) string {
	for _, n := range names {
		want := strings.ReplaceAll(strings.ToLower(n), "_", "")
		for k, v := range attrs {
			if strings.ReplaceAll(strings.ToLower(k), "_", "") == want && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// resolveVAST fills pv.VAST. It returns "VAST" when a block PV names no
// volume at all (no NGUID, id or name), else "".
func resolveVAST(pv *PV, attrs map[string]string, h pvHints) string {
	cls := h.class.Parameters
	get := func(names ...string) string {
		if v := vastAttr(attrs, names...); v != "" {
			return v
		}
		return vastAttr(cls, names...)
	}
	name, cluster, _ := strings.Cut(strings.TrimSpace(pv.Handle), "@")
	r := &VASTRef{Cluster: cluster, VIPPool: get("vip_pool_name", "vip_pool_fqdn", "vippool"), Tenant: get("tenant_name", "tenant_id", "tenant")}
	d := strings.ToLower(pv.Driver)
	nguid := hexOnly(vastAttr(attrs, "nguid"))
	sub := get("subsystem", "subsystem_name")
	block := strings.Contains(d, "block") || nguid != "" || vastAttr(attrs, "subsystem", "subsystem_nqn") != ""
	if block {
		r.Kind, r.NGUID, r.Subsystem = "block", nguid, sub
		r.VolumeID = vastAttr(attrs, "volume_id", "vast_volume_id")
		r.Volume = firstOf(vastAttr(attrs, "volume_name", "name"), name)
		r.Protocol = strings.ToLower(get("transport_type", "transport"))
		pv.Protocol = "block"
		if r.NGUID == "" && r.VolumeID == "" && r.Volume == "" {
			pv.VAST = r
			return "VAST"
		}
		pv.VAST = r
		return ""
	}
	r.Kind = "file"
	r.Volume = firstOf(vastAttr(attrs, "volume_name"), name)
	r.Root = get("root_export", "nfs_export", "export_root")
	r.Path = vastAttr(attrs, "export_path", "path", "view_path")
	if r.Path == "" && r.Root != "" && r.Volume != "" {
		r.Path = path.Join("/", r.Root, r.Volume)
	}
	if r.Path != "" {
		r.Path = path.Clean("/" + strings.TrimPrefix(r.Path, "/"))
	}
	r.QuotaID, r.ViewID = vastAttr(attrs, "quota_id"), vastAttr(attrs, "view_id")
	r.ViewPolicy = get("view_policy")
	r.Protocol = strings.ToLower(get("protocol", "mount_protocol"))
	if r.Protocol == "" {
		r.Protocol = "nfs"
	}
	pv.Protocol = "file"
	pv.VAST = r
	return ""
}

func firstOf(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// hexOnly keeps the hex digits of an id, lower case ("2E1D-E820..." -> "2e1de820...").
func hexOnly(s string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(s) {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' {
			b.WriteRune(c)
		}
	}
	return b.String()
}
