package demo

import "github.com/peleg2312/sanset/internal/config"

// OwnerRules is the demo's api.owners: application groups are named
// SG_<APP>_..., so the name gives the owner; SG_GEN and the OpenShift groups
// fall back to who uses them (vSphere cluster or OpenShift namespace).
var OwnerRules = []config.OwnerRule{{Match: `^SG_(ORA|SAP|HANA|SQL|EXCH|VDI|WEB|BACKUP)(_|$)`, Owner: "$1"}}
