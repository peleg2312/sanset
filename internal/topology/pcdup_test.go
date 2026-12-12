package topology

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

func swByName(in Inputs, name string) *mds.Inventory {
	for _, f := range in.Fabric {
		if f.Switch == name {
			return f
		}
	}
	return nil
}

// Port-channel members joining, leaving and going down are changes; a
// spelling change, a member state not given, and a switch whose
// port-channel database was not read (or that was not read at all) are not.
func TestPortChannelChanges(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	pc := func(members ...mds.PCMember) []mds.PortChannel {
		return []mds.PortChannel{{Name: "port-channel5", Members: members}}
	}
	builds := []struct {
		name string
		edit func(in *Inputs)
		want []string // details of the portchannel rows of this build
	}{
		{"first", func(in *Inputs) {
			swByName(*in, "mds-a1").PortChannels = pc(mds.PCMember{Port: "fc1/1", State: "up"}, mds.PCMember{Port: "fc1/2", State: "up"}, mds.PCMember{Port: "fc1/3", State: "up"})
		}, nil},
		{"left, joined, down; respelled and state not given are no change", func(in *Inputs) {
			swByName(*in, "mds-a1").PortChannels = []mds.PortChannel{{Name: "san-port-channel5", Members: []mds.PCMember{
				{Port: "fc01/01", State: "Up"}, {Port: "fc1/2", State: "down"}, {Port: "fc1/4", State: "up"}}}}
		}, []string{"fc1/2 of san-port-channel5 on mds-a1 went down (was up)", "fc1/3 left port-channel5 on mds-a1", "fc1/4 joined san-port-channel5 on mds-a1"}},
		{"state not given by this version", func(in *Inputs) {
			swByName(*in, "mds-a1").PortChannels = pc(mds.PCMember{Port: "fc1/1"}, mds.PCMember{Port: "fc1/2"}, mds.PCMember{Port: "fc1/4"})
		}, nil},
		{"port-channel database not read after a restart", func(in *Inputs) {}, nil},
		{"read again", func(in *Inputs) {
			swByName(*in, "mds-a1").PortChannels = pc(mds.PCMember{Port: "fc1/1"}, mds.PCMember{Port: "fc1/2"}, mds.PCMember{Port: "fc1/4"})
		}, nil},
		{"switch not read", func(in *Inputs) {
			in.Fabric = slices.DeleteFunc(in.Fabric, func(f *mds.Inventory) bool { return f.Switch == "mds-a1" })
		}, nil},
	}
	var lastID int64
	for i, b := range builds {
		e := smallEstate()
		e.in.At = t0.Add(time.Duration(i) * time.Hour)
		b.edit(&e.in)
		if _, err := Build(ctx, path, e.ex, e.in); err != nil {
			t.Fatal(b.name, err)
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		pg, err := s.Changes(ctx, ChangeQuery{Kinds: []string{ChangePortChannel}}, Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range pg.Rows {
			if r.ID > lastID {
				got = append(got, r.Detail)
				if !slices.Contains(r.Refs, "port:mds-a1/"+strings.Fields(r.Object)[1]) || !slices.Contains(r.Refs, "switch:mds-a1") {
					t.Errorf("%s: %q refs %v", b.name, r.Detail, r.Refs)
				}
			}
		}
		for _, r := range pg.Rows {
			lastID = max(lastID, r.ID)
		}
		s.Close()
		slices.Sort(got)
		if !slices.Equal(got, b.want) {
			t.Errorf("%s:\n got %q\nwant %q", b.name, got, b.want)
		}
	}
}

func TestDupFLOGICheck(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const dup = "20:00:00:25:b5:aa:00:99"
	login := func(in Inputs, sw, port string, vsan int) {
		f := swByName(in, sw)
		f.Logins = append(f.Logins, mds.Login{Port: port, VSAN: vsan, WWPN: dup})
	}
	cases := []struct {
		name string
		edit func(in Inputs)
		want string // "" no finding, else text in its detail
	}{
		{"two switches, one fabric and VSAN", func(in Inputs) {
			login(in, "mds-a1", "fc1/40", 10)
			login(in, "mds-a2", "fc1/41", 10)
		}, "mds-a1 fc1/40 and mds-a2 fc1/41"},
		{"two ports of one switch", func(in Inputs) {
			login(in, "mds-a1", "fc1/40", 10)
			login(in, "mds-a1", "fc1/41", 10)
		}, "mds-a1 fc1/40 and mds-a1 fc1/41"},
		{"VSAN not known joins any", func(in Inputs) {
			login(in, "mds-a1", "fc1/40", 0)
			login(in, "mds-a2", "fc1/41", 10)
		}, "VSAN 10"},
		{"NPIV: port-channel and its member", func(in Inputs) {
			swByName(in, "mds-a1").PortChannels = []mds.PortChannel{{Name: "port-channel5", Members: []mds.PCMember{{Port: "fc1/40"}, {Port: "fc1/41"}}}}
			login(in, "mds-a1", "port-channel5", 10)
			login(in, "mds-a1", "fc01/40", 10)
			login(in, "mds-a1", "fc1/41", 10)
		}, ""},
		{"NPIV: other spelling of the channel", func(in Inputs) {
			swByName(in, "mds-a1").PortChannels = []mds.PortChannel{{Name: "port-channel5", Members: []mds.PCMember{{Port: "fc1/40"}}}}
			login(in, "mds-a1", "san-port-channel5", 10)
			login(in, "mds-a1", "fc1/40", 10)
		}, ""},
		{"two VSANs", func(in Inputs) {
			login(in, "mds-a1", "fc1/40", 10)
			login(in, "mds-a2", "fc1/41", 30)
		}, ""},
		{"two fabrics (wwpn_two_fabrics)", func(in Inputs) {
			login(in, "mds-a1", "fc1/40", 10)
			login(in, "mds-b1", "fc1/41", 10)
		}, ""},
		{"stale switch keeps its last FLOGI list", func(in Inputs) {
			login(in, "mds-a1", "fc1/40", 10)
			login(in, "mds-a2", "fc1/41", 10)
			for _, f := range in.Fabric {
				f.Collected = t0
			}
			swByName(in, "mds-a2").Collected = t0.Add(-4 * time.Hour)
		}, ""},
		{"read too far apart (HBA may have moved between reads)", func(in Inputs) {
			login(in, "mds-a1", "fc1/40", 10)
			login(in, "mds-a2", "fc1/41", 10)
			for _, f := range in.Fabric {
				f.Collected = t0
			}
			swByName(in, "mds-a2").Collected = t0.Add(-40 * time.Minute)
		}, ""},
		{"FLOGI read failed: last known logins", func(in Inputs) {
			login(in, "mds-a1", "fc1/40", 10)
			login(in, "mds-a2", "fc1/41", 10)
			swByName(in, "mds-a2").FlogiState = mds.FlogiFailed
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "topology.db")
			e := smallEstate()
			e.in.At = t0
			c.edit(e.in)
			if _, err := Build(ctx, path, e.ex, e.in); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			fs, err := s.Findings(ctx, "wwpn_dup_flogi")
			if err != nil {
				t.Fatal(err)
			}
			var got []Finding
			for _, f := range fs {
				if strings.HasPrefix(f.Object, dup) {
					got = append(got, f)
				}
			}
			if len(fs) != len(got) {
				t.Errorf("findings on the synthetic estate itself: %v", fs)
			}
			switch {
			case c.want == "" && len(got) > 0:
				t.Errorf("want none, got %v", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0].Detail, c.want)):
				t.Errorf("want one with %q, got %v", c.want, got)
			case c.want != "" && !slices.Contains(got[0].Refs, "wwpn:"+dup):
				t.Errorf("refs %v", got[0].Refs)
			}
		})
	}
}
