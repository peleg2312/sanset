package api

import (
	"net/url"
	"strings"
)

// vcenterLink is the browser link to a host or VM in its vSphere Client.
//
// The export's url names the vCenter by the short name kuparashit uses
// ("https://vc08/host/esx1"), which a browser often cannot resolve, and not
// in the form the client opens. The host is api.vcenter_hosts[vc] when set,
// else the host of the export's url, else the vCenter name. An export url
// that already is a vSphere Client link (/ui/...) keeps its path; anything
// else becomes the client's start page https://<host>/ui/, where the object
// is found by name (the topology holds no managed object id or instance uuid
// to build the .../urn:vmomi:HostSystem:<moref>:<uuid> deep link).
// "" when there is no export url.
func (s *Server) vcenterLink(vc, export string) string {
	if export == "" {
		return ""
	}
	s.srcMu.Lock()
	host := s.VCenterHosts[vc]
	s.srcMu.Unlock()
	u, err := url.Parse(strings.TrimSpace(export))
	if err != nil || u.Host == "" {
		u = &url.URL{Scheme: "https", Host: vc}
	}
	if host != "" {
		u.Host = host
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		u.Scheme = "https"
	}
	if strings.HasPrefix(u.Path, "/ui/") || u.Path == "/ui" {
		return u.String()
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/ui/"}).String()
}
