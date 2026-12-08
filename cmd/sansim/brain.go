package main

import (
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/sim"
)

// The fake team brain (docs/simulation.md, Brain): a GitLab serving the
// sample paas-brain-san repository and the three MCP servers its .mcp.json
// names, so the collector's sync and Ask SANset's brain tools run end to end.
const (
	simBrainProject = "storage/brain-san"
	simBrainRef     = "main"
	simGitLabToken  = "sim-gitlab-token-0123456789"
)

// simBrainServers are the brain's MCP servers sansim serves, with their tokens.
var simBrainServers = []struct{ Name, Token string }{
	{"powermax", "sim-powermax-token-0123456789"},
	{"mds", "sim-mds-token-0123456789abcd"},
	{"docs-search", "sim-docs-token-0123456789abc"},
}

// brainRepo is the sample brain with its .mcp.json pointing at urls.
func brainRepo(urls map[string]string) map[string][]byte {
	tokens := map[string]string{}
	for _, s := range simBrainServers {
		tokens[s.Name] = s.Token
	}
	files := brain.SampleFiles()
	files["paas-brain-san/.mcp.json"] = brain.SampleMCPJSON(urls, tokens)
	return files
}

// serveBrain starts the fake GitLab (HTTPS, the sansim CA) on port p and
// the MCP servers (plain HTTP) on the ports after it. It writes the GitLab
// token to <dir>/brain-gitlab-token and returns the config's brain section
// and the next free port.
func serveBrain(p int, cert tls.Certificate, meter *sim.Meter, dir, ca string) (string, int) {
	urls := map[string]string{}
	gitlab := fmt.Sprintf("127.0.0.1:%d", p)
	p++
	for _, s := range simBrainServers {
		addr := fmt.Sprintf("127.0.0.1:%d", p)
		p++
		ln, err := net.Listen("tcp", addr)
		must(err)
		go http.Serve(ln, meter.Wrap("brain-"+s.Name, brain.NewFakeMCP(s.Name, s.Token)))
		urls[s.Name] = "http://" + addr + "/mcp"
	}
	g := &brain.FakeGitLab{Project: simBrainProject, Ref: simBrainRef, Token: simGitLabToken}
	g.SetRepo(brain.SampleCommit, brainRepo(urls))
	ln, err := tls.Listen("tcp", gitlab, &tls.Config{Certificates: []tls.Certificate{cert}})
	must(err)
	go http.Serve(ln, meter.Wrap("gitlab-brain", g))
	tokFile := filepath.Join(dir, "brain-gitlab-token")
	must(os.WriteFile(tokFile, []byte(simGitLabToken+"\n"), 0o600))
	log.Printf("brain: GitLab on https://%s (project %s, token in %s), MCP servers powermax %s, mds %s, docs-search %s",
		gitlab, simBrainProject, tokFile, urls["powermax"], urls["mds"], urls["docs-search"])
	return fmt.Sprintf(`brain: {gitlab_url: "https://%s", project: %s, ref: %s, token_file: %s, ca_file: %s}`,
		gitlab, simBrainProject, simBrainRef, tokFile, ca), p
}
