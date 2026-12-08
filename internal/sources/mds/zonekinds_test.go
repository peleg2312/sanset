package mds

import (
	"slices"
	"testing"
)

func TestZoneMemberKinds(t *testing.T) {
	inv := &Inventory{
		SwitchWWN: "20:00:00:00:00:00:00:01",
		Aliases:   map[string]string{"host1": "10:00:00:00:00:00:00:01"},
		Logins:    []Login{{FCID: "0x010001"}},
		Zones: []Zone{{Members: []string{"10:00:00:00:00:00:00:09"}, Refs: []MemberRef{
			{Alias: "host1"}, {Alias: "gone"},
			{Port: "fc1/1", SWWN: "20:00:00:00:00:00:00:01"}, {Port: "fc1/2", SWWN: "20:00:00:00:00:00:00:02"},
			{FCID: "0x010001"}, {FCID: "0x020002"}, {},
		}}},
	}
	s, other := ZoneMemberKinds(inv)
	want := "pwwn 1, device-alias 2 (1 in the alias database), interface 2 (1 on this switch), fcid 2 (1 logged in here), unknown form 1"
	if s != want || !slices.Equal(other, []string{"20:00:00:00:00:00:00:02"}) {
		t.Errorf("got %q %v", s, other)
	}
}
