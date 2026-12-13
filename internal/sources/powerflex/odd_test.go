package powerflex

import (
	"encoding/json"
	"testing"
)

// One odd field must not drop a whole object (an SDC, an SDS, a disk): the
// list reader counts it as unreadable and the host or server is gone.
func TestOddShapesKeepObject(t *testing.T) {
	cases := []struct {
		name string
		into func() any
		in   string
	}{
		{"sdc one ip as string", func() any { return &SDC{} }, `{"id":"1","name":"h","sdcIps":"10.0.0.1"}`},
		{"sdc null ips", func() any { return &SDC{} }, `{"id":"1","name":"h","sdcIps":null,"sdcIp":null}`},
		{"sds bool state", func() any { return &SDS{} }, `{"id":"1","name":"s","sdsState":null,"faultSetId":null}`},
		{"device state list", func() any { return &wireDevice{} }, `{"id":"1","name":"d","sdsId":"2","storagePoolId":"3","maxCapacityInKb":"1,024","errorState":null}`},
		{"gen2 pool float spare", func() any { return &gen2Pool{} }, `{"id":"1","name":"p","sparePercentage":"10","rawSizeGB":"1,000"}`},
		{"pd null state", func() any { return &ProtectionDomain{} }, `{"id":"1","name":"pd","protectionDomainState":null}`},
	}
	var sdc SDC
	json.Unmarshal([]byte(`{"id":"1","sdcIps":"10.0.0.1"}`), &sdc)
	if sdc.IP != "10.0.0.1" {
		t.Errorf("single sdcIps string: IP = %q", sdc.IP)
	}
	for _, c := range cases {
		if err := json.Unmarshal([]byte(c.in), c.into()); err != nil {
			t.Errorf("%s: object dropped: %v", c.name, err)
		}
	}
}
