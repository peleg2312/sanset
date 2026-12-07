package demo

import "github.com/peleg2312/sanset/internal/config"

// AppRules is the demo's api.apps: rules on the VM, storage group and
// OpenShift cluster names, and a few explicit tags as a CSV import would
// bring them. Everything else gets its app from what it belongs to or who uses it.
var AppRules = config.Apps{
	Rules: []config.AppRule{
		{Kind: "vm", Match: `^sap-prd-`, App: "SAP", Owner: "SAP Basis"},
		{Kind: "vm", Match: `^hana-prd-`, App: "SAP", Owner: "SAP Basis"},
		{Kind: "vm", Match: `^ora-(prod|rac)-`, App: "Oracle", Owner: "DBA"},
		{Kind: "sg", Match: `^SG_ORA`, App: "Oracle", Owner: "DBA"},
		{Kind: "vm", Match: `^sql-prd-`, App: "SQL Server", Owner: "DBA"},
		{Kind: "vm", Match: `^vdi-`, App: "VDI", Owner: "End user computing"},
		{Kind: "vm", Match: `^web-`, App: "Web", Owner: "Web team"},
		{Kind: "ocp", Match: `^ocp-`, App: "OpenShift", Owner: "Platform"},
		{Kind: "sg", Match: `^SG_OCP_`, App: "OpenShift", Owner: "Platform"},
	},
	Tags: "name,kind,app,owner\nEXCH,cluster,Exchange,Messaging\nBACKUP,cluster,Backup,Storage team\n",
}
