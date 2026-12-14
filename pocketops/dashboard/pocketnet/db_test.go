package pocketnet

import (
	"context"
	"testing"

	"pocketops/dashboard/store"
	"pocketops/dashboard/store/storetest"
)

func TestSaveScanEvents(t *testing.T) { storetest.Each(t, testSaveScanEvents) }

func testSaveScanEvents(t *testing.T, db *store.DB) {
	if err := db.Migrate("pocketnet", migrations); err != nil {
		t.Fatal(err)
	}
	n := &netDB{db}
	ctx := context.Background()
	fp := fingerprint{GatewayMAC: "aa:00:00:00:00:01", Subnet: "10.9.0.0/24", SSID: "Test"}
	scan := func(t0 int64, devs ...seenDevice) string {
		id, err := n.saveScan(ctx, scanResult{Net: fp, Started: t0, Finished: t0 + 5, WithPorts: true, Devices: devs}, 30)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	router := seenDevice{MAC: "aa:00:00:00:00:01", IP: "10.9.0.1", Ports: []Port{{Port: 22, Service: "ssh"}}}
	phone := seenDevice{MAC: "da:00:00:00:00:02", IP: "10.9.0.50", RandomMAC: true, Ports: []Port{}}

	id := scan(1000, router, phone) // both new
	scan(2000, router)              // phone left
	router2 := router
	router2.Ports = []Port{{Port: 22, Service: "ssh", Banner: "OpenSSH_9.2p1"}, {Port: 80, Service: "http", Banner: ""}} // port opened, ssh banner learned
	phone2 := phone
	phone2.IP = "10.9.0.51" // phone back with new IP
	scan(3000, router2, phone2)

	ev, err := n.events(id, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	// pages: newest first, no overlap, total counts them all
	p1, err := n.eventPage(id, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := n.eventPage(id, 2, 2)
	if p1.Total != len(ev) || len(p1.Events) != 2 || p1.Events[0] != ev[0] || p1.Events[1] != ev[1] ||
		len(p2.Events) != min(2, len(ev)-2) || p2.Events[0] != ev[2] {
		t.Fatalf("pages %+v %+v of %d", p1, p2, len(ev))
	}
	if far, _ := n.eventPage(id, 1000, 20); len(far.Events) != 0 || far.Events == nil || far.Total != len(ev) {
		t.Fatalf("past the end: %+v", far)
	}
	got := map[string]int{}
	for _, e := range ev {
		got[e.Kind]++
	}
	want := map[string]int{"new": 0, "left": 1, "joined": 1, "ip": 1, "port_open": 1}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s events = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}

	nets, _ := n.networks()
	if len(nets) != 1 || nets[0].Devices != 2 || nets[0].Online != 2 || nets[0].SSID != "Test" {
		t.Fatalf("networks: %+v", nets)
	}
	ds, _ := n.devices(id)
	for _, d := range ds {
		if d.MAC == router.MAC && (len(d.Ports) != 2 || d.Ports[0].Banner != "OpenSSH_9.2p1" || d.Ports[0].Product != "OpenSSH") {
			t.Fatalf("router ports %+v", d.Ports)
		}
		if d.MAC == phone.MAC && (d.Ports == nil || len(d.Ports) != 0) {
			t.Fatalf("phone ports must be checked-and-empty, got %v", d.Ports)
		}
	}

	// retention: a scan far in the future drops the old scans and their events
	scan(3000+40*86400, router2, phone2)
	ev, _ = n.events(id, 0, 100)
	if len(ev) != 0 {
		t.Fatalf("old events must be gone, got %d", len(ev))
	}
	if err := n.setLabel("device", store.HashID("dev", id, phone.MAC), "Test phone"); err != nil {
		t.Fatal(err)
	}
}
