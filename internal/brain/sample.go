package brain

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"io/fs"
	"sort"
	"strings"
	"sync"
	"time"
)

// The sample team brain: a small paas-brain-san repository (plugin, team
// knowledge, rules) for the demos, sansim's fake GitLab and the tests.
//
//go:embed all:sample
var sampleFS embed.FS

// SampleCommit is the fake head commit of the sample repository.
const SampleCommit = "3f1c2a9b7e4d5c6a8b9c0d1e2f3a4b5c6d7e8f90"

// SampleFiles returns the sample repository (path -> content).
func SampleFiles() map[string][]byte {
	out := map[string][]byte{}
	fs.WalkDir(sampleFS, "sample", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := sampleFS.ReadFile(p)
		out[strings.TrimPrefix(p, "sample/")] = b
		return nil
	})
	return out
}

// Archive packs repository files as GitLab does (.tar.gz, one top folder).
func Archive(files map[string][]byte, top string) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	for _, n := range names {
		tw.WriteHeader(&tar.Header{Name: top + "/" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(files[n])), ModTime: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)})
		tw.Write(files[n])
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

var (
	sampleOnce sync.Once
	sampleB    *Bundle
	sampleErr  error
)

// SampleBundle is the sample repository read the way a sync reads GitLab.
func SampleBundle() (*Bundle, error) {
	sampleOnce.Do(func() {
		sampleB, sampleErr = FromFiles(SampleFiles(), "", 3)
		if sampleB != nil {
			sampleB.Project, sampleB.Ref, sampleB.Commit = "storage/brain-san", "main", SampleCommit
			sampleB.CommittedAt = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
			sampleB.Message, sampleB.Author = "notes: uni02 failover capture", "brain-san notes hook"
		}
	})
	if sampleErr != nil {
		return nil, sampleErr
	}
	b := *sampleB
	return &b, nil
}

// SampleMCPJSON is the sample .mcp.json with the servers' addresses
// replaced (sansim points them at its fake servers).
func SampleMCPJSON(urls map[string]string, tokens map[string]string) []byte {
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	json.Unmarshal(SampleFiles()["paas-brain-san/.mcp.json"], &doc)
	for name, u := range urls {
		if e, ok := doc.MCPServers[name]; ok {
			e["url"] = u
			if t := tokens[name]; t != "" {
				e["headers"] = map[string]string{"Authorization": "Bearer " + t}
			}
		}
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	return b
}
