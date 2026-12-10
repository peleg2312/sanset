package sim

// FaultMDSFLOGIEmpty: the last switch answers "show flogi database" with
// 200 and an empty table (a release whose FLOGI layout the parser does
// not know, or a cut-short chunked read look the same to SANset), while its
// interfaces show F ports up and its zoneset reads fine. SANset must keep
// the switch's last logins and say why on the source, not save an
// inventory with no login (every HBA on it "not logged in").
const FaultMDSFLOGIEmpty = "mds-flogi-empty"

func init() { FaultModes = append(FaultModes, FaultMDSFLOGIEmpty) }

// mdsFaultFLOGI empties switch i's FLOGI answer for FaultMDSFLOGIEmpty.
func (e *Estate) mdsFaultFLOGI(i int, body any) any {
	if !e.Fault(FaultMDSFLOGIEmpty) || i != e.Scale.Switches-1 {
		return body
	}
	return map[string]any{"TABLE_flogi_entry": map[string]any{"ROW_flogi_entry": []any{}}}
}
