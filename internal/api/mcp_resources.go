package api

// MCP resources: small read-only documents a client can load to ground
// itself before it calls tools: the diagnosis cause codes and the limits in
// force now. Both are cheap (no source call, no topology read).

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

// causesDoc is the "Causes" section of docs/diagnosis.md (TestCausesDocSync
// keeps the copy equal; run it with -update after editing the doc).
//
//go:embed mcpres/causes.md
var causesDoc string

type mcpResource struct {
	URI, Name, Title, Description, MIME string
	read                                func() (string, error)
}

var mcpResourceList = []mcpResource{
	{
		URI: "sanset://docs/diagnosis", Name: "diagnosis-causes", Title: "Diagnosis cause codes",
		Description: "Every cause code diagnose_vm can give (pmax-*, pf-*, na-*, fab-*, host-*), in the order they are ruled in, with the rule for each.",
		MIME:        "text/markdown",
		read:        func() (string, error) { return "# SANset diagnosis\n\n" + causesDoc, nil },
	},
	{
		URI: "sanset://thresholds", Name: "thresholds", Title: "Current limits",
		Description: "The limits in force now (Settings > Thresholds): slow (ms and times normal), MDS port and TxWait, PowerMax FE port, director, queue and host I/O limit, IOPS jump, anomaly score, capacity surge, PVC fullness.",
		MIME:        "application/json",
		read: func() (string, error) {
			b, err := json.MarshalIndent(map[string]any{
				"about": "A VM or storage group is slow when its write latency is at least slow_ms AND slow_ratio times its 4-week normal. " +
					"*_warn and *_bad are percentages unless the name says otherwise; docs/diagnosis.md explains each.",
				"limits": lim(),
			}, "", "  ")
			return string(b), err
		},
	},
	{
		URI: "sanset://recipes", Name: "recipes", Title: "Investigation recipes",
		Description: "The investigation recipes (also served as prompts): name, when to use it and its arguments.",
		MIME:        "text/markdown",
		read: func() (string, error) {
			s := "# SANset investigation recipes\n\nGet one with prompts/get; each is a plan of SANset tool calls.\n\n"
			for _, r := range recipeList {
				s += fmt.Sprintf("- `%s` (%s): %s", r.Name, r.Title, r.Description)
				for i, a := range r.Args {
					if i == 0 {
						s += " Arguments:"
					}
					req := ""
					if a.Required {
						req = ", required"
					}
					s += fmt.Sprintf(" %s (%s%s);", a.Name, a.Description, req)
				}
				s += "\n"
			}
			return s, nil
		},
	},
}

func mcpResources() map[string]any {
	out := make([]map[string]any, 0, len(mcpResourceList))
	for _, r := range mcpResourceList {
		out = append(out, map[string]any{"uri": r.URI, "name": r.Name, "title": r.Title, "description": r.Description, "mimeType": r.MIME})
	}
	return map[string]any{"resources": out}
}

func mcpReadResource(uri string) (map[string]any, *rpcErr) {
	for _, r := range mcpResourceList {
		if r.URI != uri {
			continue
		}
		text, err := r.read()
		if err != nil {
			return nil, &rpcErr{-32603, err.Error()}
		}
		return map[string]any{"contents": []map[string]any{{"uri": r.URI, "mimeType": r.MIME, "text": text}}}, nil
	}
	// The spec's "resource not found" code.
	return nil, &rpcErr{-32002, "resource not found: " + uri}
}
