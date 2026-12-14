package redfish

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// maxPCIDevices mirrors the MaxItems marker on MachineInventory.PCIDevices.
const maxPCIDevices = 64

// pciDeviceJSON mirrors the PCI device document of Systems/{id}/PCIDevices on an
// iLO, which gives the vendor and device identifiers as decimal integers.
// They are kept raw: a firmware that sends a string ("0x10DE") must not fail
// the whole probe.
type pciDeviceJSON struct {
	Name           string          `json:"Name"`
	DeviceType     string          `json:"DeviceType"`
	VendorID       json.RawMessage `json:"VendorID"`
	DeviceID       json.RawMessage `json:"DeviceID"`
	UEFIDevicePath string          `json:"UEFIDevicePath"`
}

// pciID reads an identifier from a JSON number or a decimal / 0x-prefixed string.
// It reports false for anything else, or a value outside 0..65535.
func pciID(raw json.RawMessage) (int32, bool) {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 0, 32)
	if err != nil || n < 0 || n > 0xFFFF {
		return 0, false
	}
	return int32(n), true
}

// readPCIDevices reads the PCI devices the BMC lists, best effort: a BMC without
// the collection, or one that answers badly, leaves the list empty and does not
// fail the probe, which the rest of the inventory must survive.
func (c *client) readPCIDevices(ctx context.Context, collectionPath string, snap *Snapshot) {
	refs, err := c.collectionMembers(ctx, collectionPath)
	if err != nil {
		return
	}
	// Cut at the inventory's own limit before reading, not after: a BMC that is slow
	// would cost one HTTP timeout per member before the rest of the probe could run.
	refs = refs[:min(len(refs), maxPCIDevices)]
	for _, ref := range refs {
		if ctx.Err() != nil {
			return
		}
		var d pciDeviceJSON
		if gerr := c.get(ctx, ref, &d); gerr != nil {
			continue
		}
		vendor, okV := pciID(d.VendorID)
		device, okD := pciID(d.DeviceID)
		if !okV || !okD {
			continue
		}
		snap.Inventory.PCIDevices = append(snap.Inventory.PCIDevices, PCIDevice{
			Name: d.Name, DeviceType: d.DeviceType, VendorID: vendor, DeviceID: device, Path: d.UEFIDevicePath,
		})
	}
}
