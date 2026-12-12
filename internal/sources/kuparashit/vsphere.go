package kuparashit

import (
	"encoding/json"
	"strconv"
	"strings"
)

// vSphere facts beyond kuparashit's own fields (docs/vsphere-facts.md). A
// direct vCenter source writes them into the same export; a kuparashit
// download may carry some of them under these names (check on site). When
// a field is missing it stays nil / "": the UI says "not read", never 0.
//
//	"ds":  {"free": 123, "uncommitted": 456, "vmfs_version": "6.82",
//	        "vmfs_major": 6, "unmap_priority": "low", "unmap_granularity_kb": 1024}
//	"vms": {"vdisks": [{"unit": "scsi0:1", "file": "[ds1] vm/vm.vmdk",
//	        "size_kb": 1048576, "provision": "thin", "rdm": "naa...",
//	        "rdm_mode": "physical", "sharing": "sharingMultiWriter",
//	        "bus_sharing": "physicalSharing", "mode": "persistent"}]}

// DSFacts is a datastore's space and VMFS facts as vSphere reports them.
type DSFacts struct {
	// Free: summary.freeSpace in bytes. Uncommitted: summary.uncommitted,
	// what thin disks may still grow by. nil = not in the export.
	Free, Uncommitted *int64
	VMFSVersion       string // "6.82"
	VMFSMajor         int    // 5, 6; 0 = not given
	UnmapPriority     string // none | low | medium | high; "" = not given
	UnmapGranKB       int    // 0 = not given
}

// VDisk is one virtual disk of a VM with its RVTools-style facts.
type VDisk struct {
	Unit       string `json:"unit"` // scsi0:1, nvme0:0, sata0:0
	Datastore  string `json:"datastore,omitempty"`
	File       string `json:"file,omitempty"`
	SizeKB     int64  `json:"size_kb,omitempty"`
	Provision  string `json:"provision,omitempty"` // thin | thick-lazy | thick-eager | rdm
	RDM        string `json:"rdm,omitempty"`       // the device of a raw device mapping
	RDMMode    string `json:"rdm_mode,omitempty"`  // physical | virtual
	Sharing    string `json:"sharing,omitempty"`   // sharingNone | sharingMultiWriter
	BusSharing string `json:"bus_sharing,omitempty"`
	Mode       string `json:"mode,omitempty"` // persistent, independent_persistent, ...
}

// Provisioned is what the datastore's disks may grow to: capacity - free +
// uncommitted (vSphere's "Provisioned space"); ok false when not read.
func (d Datastore) Provisioned() (int64, bool) {
	if d.Free == nil || d.Uncommitted == nil || d.Size <= 0 {
		return 0, false
	}
	return int64(d.Size) - *d.Free + *d.Uncommitted, true
}

// readDSFacts reads the optional fields of one datastore record. unit is the
// unit the plain size was read in ("GB", "MB" or ""): a plain free number
// is taken in the same unit.
func readDSFacts(b []byte, unit string) DSFacts {
	var in map[string]json.RawMessage
	if json.Unmarshal(b, &in) != nil {
		return DSFacts{}
	}
	f := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		f[strings.ToLower(k)] = v
	}
	first := func(keys ...string) json.RawMessage {
		for _, k := range keys {
			if v, ok := f[k]; ok && len(v) > 0 && string(v) != "null" {
				return v
			}
		}
		return nil
	}
	size := func(keys ...string) *int64 {
		v := first(keys...)
		if v == nil {
			return nil
		}
		n, err := ParseSize(v)
		if err != nil || n < 0 {
			return nil
		}
		if plainNumber(v) {
			switch unit {
			case "GB":
				n = int64(sizeFloat(v) * (1 << 30))
			case "MB":
				n <<= 20
			}
		}
		return &n
	}
	intOf := func(keys ...string) int {
		n, _ := strconv.Atoi(looseStr(first(keys...)))
		return n
	}
	out := DSFacts{
		Free:          size("free", "free_space", "freespace", "free_bytes"),
		Uncommitted:   size("uncommitted", "uncommitted_bytes"),
		VMFSVersion:   looseStr(first("vmfs_version", "vmfs")),
		VMFSMajor:     intOf("vmfs_major"),
		UnmapPriority: strings.ToLower(looseStr(first("unmap_priority", "unmap"))),
		UnmapGranKB:   intOf("unmap_granularity_kb", "unmap_granularity"),
	}
	if out.VMFSMajor == 0 && out.VMFSVersion != "" {
		m, _, _ := strings.Cut(strings.TrimPrefix(strings.ToUpper(out.VMFSVersion), "VMFS"), ".")
		out.VMFSMajor, _ = strconv.Atoi(strings.TrimSpace(m))
	}
	// A provisioned number instead of uncommitted (PowerCLI's ProvisionedSpaceGB): uncommitted = provisioned - used.
	if out.Uncommitted == nil && out.Free != nil {
		if p := size("provisioned", "provisioned_bytes"); p != nil {
			if sz, err := ParseSize(first("size")); err == nil && sz > 0 {
				if unit == "GB" {
					sz = int64(sizeFloat(first("size")) * (1 << 30))
				} else if unit == "MB" {
					sz <<= 20
				}
				u := max(*p-(sz-*out.Free), 0)
				out.Uncommitted = &u
			}
		}
	}
	return out
}

// readVDisks reads a VM's vdisks list; entries that are not objects are skipped.
func readVDisks(b json.RawMessage) []VDisk {
	if len(b) == 0 {
		return nil
	}
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	var out []VDisk
	for _, r := range raw {
		var d VDisk
		if json.Unmarshal(r, &d) == nil && (d.Unit != "" || d.File != "" || d.RDM != "") {
			d.RDM = strings.ToLower(strings.TrimSpace(d.RDM))
			out = append(out, d)
		}
	}
	return out
}
