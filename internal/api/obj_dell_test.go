package api

import "testing"

func TestSGOfLink(t *testing.T) {
	for _, c := range []struct{ link, a, sg string }{
		{"/o/pmax-sg?array=000197900560&sg=SG_SQL_PRD_RDM", "000197900560", "SG_SQL_PRD_RDM"},
		{"/luns?group=000197900560%2FSG_A", "000197900560", "SG_A"},
		{"/luns?group=000197900560/SG_A", "000197900560", "SG_A"},
		{"/arrays/x", "", ""},
	} {
		if a, sg := sgOfLink(c.link); a != c.a || sg != c.sg {
			t.Errorf("%s: %q %q, want %q %q", c.link, a, sg, c.a, c.sg)
		}
	}
}
