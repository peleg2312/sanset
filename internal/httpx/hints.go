package httpx

// sourceHints are what to check for a kind on one kind of source, from
// the vendors' own docs (docs/diagnostics.md "Vendor behaviour"), keyed by
// the Kind* of Explain. The generic sentence (KindText) already says what to
// check in general; these add the source's own words.
var sourceHints = map[string]map[string]string{
	"unisphere": {
		KindNotFound:   "this address is not on this Unisphere version: SANset tries the other known addresses (enhanced, classic sloprovisioning, system) by itself. If every one answers 404, check that the url is https://host:8443 with no path",
		KindForbidden:  "the user needs the Monitor role (or higher) on each array in Unisphere > Users and Groups; arrays it cannot see are left out",
		KindRefused:    "Unisphere listens on 8443 by default: check the port in the url",
		KindAuthPaused: "Unisphere locks a user after repeated failed logins; unlock it in Unisphere and fix the password Secret first",
	},
	"aria": {
		KindNotFound:   "the Suite API lives at /suite-api on the Aria Operations (VCF Operations) node or its load balancer: the url must be https://host with no path",
		KindForbidden:  "give the user a read-only role with access to the vCenter adapter objects (Administration > Access Control); a user with no object scope also sees empty lists",
		KindAuth:       "check the user, the password Secret and auth_source (the LDAP/AD source name for a domain user; empty for a local user)",
		KindAuthPaused: "Aria locks a local user after repeated failed logins; unlock it under Administration > Access Control",
	},
	"mds": {
		KindNotFound:      "NX-API is not enabled on this switch: 'feature nxapi' on the switch (read-only for SANset), and check the port ('show nxapi': https port, default 443 or 8443; or http:// with the http port, default 80)",
		KindRefused:       "NX-API does not listen on that port: 'feature nxapi' and 'show nxapi' on the switch gives the HTTPS port (or the HTTP port, for an http:// url)",
		KindForbidden:     "the user needs the network-operator role on the switch",
		KindHeaderTimeout: "the switch builds its whole answer before sending it: a busy supervisor can take minutes for large show commands",
	},
	"powerflex": {
		KindNotFound:  "use the PowerFlex Gateway (3.x) or PowerFlex Manager (4.x) address in the url, with no path",
		KindForbidden: "the user needs the Monitor role on the PowerFlex system",
	},
	"openshift": {
		KindAuth:      "the service account token was refused: check the token Secret (a new token after the account was recreated)",
		KindForbidden: "the service account needs get/list on persistentvolumes, persistentvolumeclaims, pods and nodes (a cluster-reader binding)",
		KindRefused:   "the Kubernetes API listens on 6443: the url is https://api.<cluster>:6443",
		KindAnonymous: "give the source a username + password_file (it then signs in through the OpenShift OAuth server), or a service-account token: oc create sa sanset-reader -n sanset; oc adm policy add-cluster-role-to-user cluster-reader -z sanset-reader -n sanset; oc create token sanset-reader -n sanset --duration=8760h",
	},
	"ucs": {
		KindAuth:     "UCS Central/UCSM refused the login: a domain user is written domain\\user (ucs-<domain>\\user on UCSM); check the password Secret",
		KindNotFound: "the XML API is at /nuova on UCS Manager and UCS Central: the url must have no path",
	},
	"vcenter": {
		KindNotFound:  "the vSphere API is at /sdk on the vCenter: the url must be https://vcenter with no path",
		KindForbidden: "give the user the Read-only role at the vCenter root, propagated to children",
		KindRefused:   "the vCenter API listens on 443: check the port in the url",
	},
	"kuparashit": {
		KindAuth:      "the kuparashit API token was refused: check the token Secret and the token header in the source settings",
		KindForbidden: "the kuparashit token is valid but may not read the exports: ask the kuparashit team for read access",
	},
}

// SourceHint is the source-specific hint for a kind on a source of type typ
// ("" when it has none).
func SourceHint(typ, kind string) string { return sourceHints[typ][kind] }
