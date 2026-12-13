package redfish

import (
	"context"
	"encoding/json"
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
