package httpx

// sourceHints are what to check for a class on one kind of source, from
// the vendors' own docs (docs/diagnostics.md "Vendor behaviour"). The
// generic ClassText hint is used when a source has none.
var sourceHints = map[string]map[string]string{
	"unisphere": {
		ClassNotFound:  "SANset needs Unisphere for PowerMax 10.1 or later (the enhanced performance API under /univmax/restapi/101 and later); an older Unisphere answers 404. Check the version on this page and that the url is https://host:8443 with no path",
		ClassForbidden: "the user needs the Monitor role (or higher) on each array in Unisphere > Users and Groups; arrays it cannot see are left out",
		ClassRefused:   "Unisphere listens on 8443 by default: check the port in the url",
		ClassLocked:    "Unisphere locks a user after repeated failed logins; unlock it in Unisphere and fix the password Secret first",
	},
	"aria": {
		ClassNotFound:  "the Suite API lives at /suite-api on the Aria Operations (VCF Operations) node or its load balancer: the url must be https://host with no path",
		ClassForbidden: "give the user a read-only role with access to the vCenter adapter objects (Administration > Access Control); a user with no object scope also sees empty lists",
		ClassAuth:      "check the user, the password Secret and auth_source (the LDAP/AD source name for a domain user; empty for a local user)",
		ClassLocked:    "Aria locks a local user after repeated failed logins; unlock it under Administration > Access Control",
	},
	"mds": {
		ClassNotFound:  "NX-API is not enabled on this switch: 'feature nxapi' on the switch (read-only for SANset), and check the port (nxapi https port, default 443 or 8443)",
		ClassRefused:   "NX-API does not listen on that port: 'feature nxapi' and 'show nxapi' on the switch give the HTTPS port",
		ClassForbidden: "the user needs the network-operator role on the switch",
		ClassTimeout:   "the switch builds its whole answer before sending it: a busy supervisor can take minutes for large show commands",
	},
	"powerflex": {
		ClassNotFound:  "use the PowerFlex Gateway (3.x) or PowerFlex Manager (4.x) address in the url, with no path",
		ClassForbidden: "the user needs the Monitor role on the PowerFlex system",
	},
	"openshift": {
		ClassAuth:      "the service account token was refused: check the token Secret (a new token after the account was recreated)",
		ClassForbidden: "the service account needs get/list on persistentvolumes, persistentvolumeclaims, pods and nodes (a cluster-reader binding)",
		ClassRefused:   "the Kubernetes API listens on 6443: the url is https://api.<cluster>:6443",
	},
	"ucs": {
		ClassAuth:     "UCS Central/UCSM refused the login: a domain user is written domain\\user (ucs-<domain>\\user on UCSM); check the password Secret",
		ClassNotFound: "the XML API is at /nuova on UCS Manager and UCS Central: the url must have no path",
	},
	"kuparashit": {
		ClassAuth:      "the kuparashit API token was refused: check the token Secret and the token header in the source settings",
		ClassForbidden: "the kuparashit token is valid but may not read the exports: ask the kuparashit team for read access",
	},
}

// SourceHint is the hint for class on a source of type typ.
func SourceHint(typ, class string) string {
	if h := sourceHints[typ][class]; h != "" {
		return h
	}
	_, h := ClassText(class)
	return h
}
