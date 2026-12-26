package redfish

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestProbeReadsPCIDevices(t *testing.T) {
	routes := fullRoutes()
	routes["/redfish/v1/Systems/1/PCIDevices/"] = "pci_devices.json"
	routes["/redfish/v1/Systems/1/PCIDevices/8/"] = "pci_devices_8.json"
	routes["/redfish/v1/Systems/1/PCIDevices/9/"] = "pci_devices_9.json"
	routes["/redfish/v1/Systems/1/PCIDevices/10/"] = "pci_devices_10.json"
	snap, err := insecureClient(serveFixtures(t, routes).URL).Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	got := snap.Inventory.PCIDevices
	// The third device has no readable identifiers: it is left out, the probe lives.
	if len(got) != 2 {
		t.Fatalf("PCIDevices = %+v, want 2", got)
	}
	if p := got[0]; p.Name != "Video Controller" || p.VendorID != 0x10DE || p.DeviceID != 0x1BB3 || p.Path == "" {
		t.Errorf("first device = %+v, want the NVIDIA Tesla P4 as the BMC lists it", p)
	}
}

// A BMC without the collection leaves the list empty and the probe whole.
func TestProbeWithoutPCIDevicesStillSucceeds(t *testing.T) {
	snap, err := insecureClient(serveFixtures(t, fullRoutes()).URL).Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if len(snap.Inventory.PCIDevices) != 0 {
		t.Errorf("PCIDevices = %+v, want none", snap.Inventory.PCIDevices)
	}
}

func TestPCIIDAcceptsNumbersAndStrings(t *testing.T) {
	for raw, want := range map[string]int32{`4318`: 4318, `"4318"`: 4318, `"0x10DE"`: 4318, `0`: 0} {
		if got, ok := pciID(json.RawMessage(raw)); !ok || got != want {
			t.Errorf("pciID(%s) = %d, %v; want %d", raw, got, ok, want)
		}
	}
	for _, raw := range []string{``, `null`, `"none"`, `-1`, `70000`} {
		if _, ok := pciID(json.RawMessage(raw)); ok {
			t.Errorf("pciID(%q) read as an identifier", raw)
		}
	}
}

// A BMC that lists more devices than the inventory keeps is not read past the limit.
func TestPCIDevicesAreNotReadPastTheLimit(t *testing.T) {
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/Systems/1/PCIDevices/{$}", func(w http.ResponseWriter, r *http.Request) {
		members := make([]map[string]string, 0, 200)
		for i := range 200 {
			members = append(members, map[string]string{"@odata.id": fmt.Sprintf("/redfish/v1/Systems/1/PCIDevices/%d/", i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Members": members})
	})
	mux.HandleFunc("/redfish/v1/Systems/1/PCIDevices/{id}/{$}", func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		_, _ = w.Write([]byte(`{"Name":"d","DeviceType":"x","VendorID":1,"DeviceID":2}`))
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	var snap Snapshot
	insecureClient(srv.URL).(*client).readPCIDevices(context.Background(), "/redfish/v1/Systems/1/PCIDevices/", &snap)
	if n := reads.Load(); n != maxPCIDevices {
		t.Errorf("device reads = %d, want %d", n, maxPCIDevices)
	}
	if got := len(snap.Inventory.PCIDevices); got != maxPCIDevices {
		t.Errorf("PCIDevices = %d, want %d", got, maxPCIDevices)
	}
}
