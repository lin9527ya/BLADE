package db

import (
	"errors"
	"net"
	"reflect"
	"testing"
)

func TestIsTUNFakeIP(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"198.18.0.1", true},
		{"198.18.0.239", true},
		{"198.18.255.254", true},
		{"198.19.0.1", true},
		{"198.19.255.255", true},
		{" 198.18.1.142 ", true},
		{"198.18.0.0/24", true},
		{"::ffff:198.18.0.5", true},
		{"198.17.255.255", false},
		{"198.20.0.1", false},
		{"192.168.1.1", false},
		{"10.0.0.1", false},
		{"8.8.8.8", false},
		{"example.com", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsTUNFakeIP(tc.in); got != tc.want {
			t.Errorf("IsTUNFakeIP(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if IsTUNFakeIPAddr(nil) {
		t.Fatal("nil IP must not be fake-ip")
	}
	if !IsTUNFakeIPAddr(net.ParseIP("198.18.3.88")) {
		t.Fatal("198.18.3.88 must be detected as fake-ip")
	}
}

func TestFilterFakeIPRecordValues(t *testing.T) {
	kept, stripped := FilterFakeIPRecordValues([]string{"198.18.0.239", "1.2.3.4", "198.19.1.2,5.6.7.8"})
	wantKept := []string{"1.2.3.4", "5.6.7.8"}
	wantStripped := []string{"198.18.0.239", "198.19.1.2"}
	if !reflect.DeepEqual(kept, wantKept) {
		t.Fatalf("kept = %v, want %v", kept, wantKept)
	}
	if !reflect.DeepEqual(stripped, wantStripped) {
		t.Fatalf("stripped = %v, want %v", stripped, wantStripped)
	}
}

func TestAssetUpsertsFilterTUNFakeIP(t *testing.T) {
	d, as, _ := testSetup(t)
	t.Cleanup(func() { d.Close() })

	task, err := d.CreateTask("fakeip-filter-test", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	// 1. UpsertIP rejects 198.18.0.0/15
	if _, err := as.UpsertIP(UpsertIPReq{IP: "198.18.0.239", TaskID: task.ID}); !errors.Is(err, ErrAssetIPFakeIP) {
		t.Fatalf("UpsertIP(fake-ip) err = %v, want ErrAssetIPFakeIP", err)
	}

	// 2. UpsertSubdomain keeps real subdomain, strips fake-ip, and creates no ip asset
	subDomain := "fakeip-sub.fakeip-test.example"
	rootDomain := "fakeip-test.example"
	subID, err := as.UpsertSubdomain(UpsertSubdomainReq{
		Domain:      subDomain,
		RecordType:  "A",
		RecordValue: []string{"198.18.0.239"},
		TaskID:      task.ID,
	})
	if err != nil {
		t.Fatalf("UpsertSubdomain failed: %v", err)
	}
	t.Cleanup(func() {
		d.Exec(`DELETE FROM assets WHERE domain IN ($1, $2)`, subDomain, rootDomain)
	})

	getAsset := func(id int64) *Asset {
		t.Helper()
		list, err := as.GetByIDs([]int64{id})
		if err != nil {
			t.Fatalf("GetByIDs(%d): %v", id, err)
		}
		if len(list) != 1 {
			t.Fatalf("GetByIDs(%d) len = %d, want 1", id, len(list))
		}
		return list[0]
	}

	subAsset := getAsset(subID)
	if subAsset.IP != "" {
		t.Fatalf("subdomain IP = %q, want empty after fake-ip strip", subAsset.IP)
	}
	if len(subAsset.RecordValue) != 0 {
		t.Fatalf("subdomain RecordValue = %v, want empty", subAsset.RecordValue)
	}
	var fakeIPCount int
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE type='ip' AND ip='198.18.0.239'`).Scan(&fakeIPCount); err != nil {
		t.Fatal(err)
	}
	if fakeIPCount != 0 {
		t.Fatalf("found %d fake ip rows created as side effect", fakeIPCount)
	}

	// 3. UpsertHTTPService strips fake enrichment IP but keeps real URL; rejects literal fake-ip URL
	svcURL := "https://" + subDomain
	svcID, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL:    svcURL,
		IP:     "198.18.0.231",
		TaskID: task.ID,
	})
	if err != nil {
		t.Fatalf("UpsertHTTPService(real URL + fake IP): %v", err)
	}
	t.Cleanup(func() { deleteAsset(d, svcID) })
	svcAsset := getAsset(svcID)
	if svcAsset.IP != "" {
		t.Fatalf("service IP = %q, want empty after fake-ip strip", svcAsset.IP)
	}
	if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "http://198.18.0.231/", TaskID: task.ID}); !errors.Is(err, ErrAssetIPFakeIP) {
		t.Fatalf("UpsertHTTPService(fake-ip URL) err = %v, want ErrAssetIPFakeIP", err)
	}

	// 4. UpsertEndpoint strips fake IP and rejects literal fake-ip URL
	epID, err := as.UpsertEndpoint(UpsertEndpointReq{
		URL:    svcURL + "/api/ping",
		Method: "GET",
		IP:     "198.18.0.232",
		TaskID: task.ID,
	})
	if err != nil {
		t.Fatalf("UpsertEndpoint(real URL + fake IP): %v", err)
	}
	t.Cleanup(func() { deleteAsset(d, epID) })
	epAsset := getAsset(epID)
	if epAsset.IP != "" {
		t.Fatalf("endpoint IP = %q, want empty after fake-ip strip", epAsset.IP)
	}
	if _, err := as.UpsertEndpoint(UpsertEndpointReq{URL: "http://198.18.0.232/api", Method: "GET", TaskID: task.ID}); !errors.Is(err, ErrAssetIPFakeIP) {
		t.Fatalf("UpsertEndpoint(fake-ip URL) err = %v, want ErrAssetIPFakeIP", err)
	}

	// 5. AddAutoScope ignores fake IP
	if err := as.AddAutoScope(task.ID, "ip", "", "", "198.18.0.239"); err != nil {
		t.Fatalf("AddAutoScope(fake-ip): %v", err)
	}
	scopes, err := as.ListTaskScope(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range scopes {
		if IsTUNFakeIP(sc.Net) || IsTUNFakeIP(sc.Value) || IsTUNFakeIP(sc.Domain) {
			t.Fatalf("AddAutoScope inserted fake-ip scope: %+v", sc)
		}
	}
}
