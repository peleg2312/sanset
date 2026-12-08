package analysis

// PCMemberRule: uneven traffic across the members of one port-channel
// (docs/portchannel.md). A port-channel spreads exchanges over its members,
// so their utilisation (0..1) should be about equal; one member at twice its
// peers and over 20% of line rate means the load is not spread (a member
// added without the others, a flapping member that came back, a hash that
// sends the big flows one way). Two- and three-member channels use the
// small-group rule: 3x every other member while they stay under 20%.
var PCMemberRule = Rule{Z: 3.5, Ratio: 2, Floor: 0.2, MinScale: 0.05, MinPeers: 3, SmallRatio: 3}
