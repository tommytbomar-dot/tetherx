// Package aoa implements USB Android Open Accessory (AOA v1/v2) discovery,
// mode switching, and bulk-transfer transport links over libusb-1.0.
package aoa

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tetherx/tetherx/internal/transport"
)

const (
	// VendorIDGoogle is Google's USB Vendor ID used for AOA-enumerated devices.
	VendorIDGoogle uint16 = 0x18D1

	// Google AOA Product IDs (0x2D00-0x2D05).
	PIDAccessory         uint16 = 0x2D00
	PIDAccessoryADB      uint16 = 0x2D01
	PIDAudio             uint16 = 0x2D02
	PIDAudioADB          uint16 = 0x2D03
	PIDAccessoryAudio    uint16 = 0x2D04
	PIDAccessoryAudioADB uint16 = 0x2D05

	// AOA USB control request codes.
	ReqGetProtocol uint8 = 51
	ReqSendString  uint8 = 52
	ReqStart       uint8 = 53

	// Standard USB vendor control bmRequestType values.
	ReqTypeInVendor  uint8 = 0xC0
	ReqTypeOutVendor uint8 = 0x40

	// AOA SEND_STRING wIndex slots.
	StringManufacturer uint16 = 0
	StringModel        uint16 = 1
	StringDescription  uint16 = 2
	StringVersion      uint16 = 3
	StringURI          uint16 = 4
	StringSerial       uint16 = 5

	// DefaultBulkBufferSize is the 64 KiB bulk read/write buffer size.
	DefaultBulkBufferSize = 64 * 1024

	// DefaultControlTimeout bounds AOA control transfers.
	DefaultControlTimeout = 2 * time.Second
	// DefaultBulkWriteTimeout bounds individual bulk OUT transfers.
	DefaultBulkWriteTimeout = 2 * time.Second
	// DefaultBulkReadSliceTimeout allows Read to observe Close promptly without busy-waiting.
	DefaultBulkReadSliceTimeout = 200 * time.Millisecond
	// DefaultPollInterval controls USB device scanning frequency in Watcher.
	DefaultPollInterval = 750 * time.Millisecond
	// DefaultReenumTimeout bounds waiting for USB re-enumeration after AOA START.
	DefaultReenumTimeout = 6 * time.Second

	endpointDirMask      uint8 = 0x80
	endpointDirIn        uint8 = 0x80
	endpointDirOut       uint8 = 0x00
	endpointTransferMask uint8 = 0x03
	endpointTransferBulk uint8 = 0x02

	adbInterfaceClass    uint8 = 0xFF
	adbInterfaceSubClass uint8 = 0x42
	adbInterfaceProtocol uint8 = 0x01

	ptpMTPInterfaceClass uint8 = 0x06
)

var (
	// ErrUnsupported is returned when the binary was built without -tags aoa.
	ErrUnsupported = errors.New("aoa: USB AOA transport requires building with -tags aoa")
	// ErrDeviceNotFound indicates no matching USB Android/AOA device is attached.
	ErrDeviceNotFound = errors.New("aoa: matching USB device not found")
	// ErrNoBulkEndpoints indicates interface 0 lacked a bulk IN and bulk OUT endpoint pair.
	ErrNoBulkEndpoints = errors.New("aoa: bulk IN/OUT endpoints not found on interface 0")
	// ErrProtocolSupport indicates the device returned an unsupported AOA protocol version.
	ErrProtocolSupport = errors.New("aoa: device does not support Android Open Accessory protocol")
)

var knownAndroidVendors = []uint16{
	0x18D1, // Google
	0x04E8, // Samsung
	0x22B8, // Motorola
	0x0BB4, // HTC
	0x2717, // Xiaomi
	0x2A70, // OnePlus
	0x12D1, // Huawei
	0x1004, // LG
	0x0FCE, // Sony
	0x05C6, // Qualcomm
	0x2AE5, // Fairphone
	0x2B0E, // Nothing / OEM
}

// USBDeviceInfo describes a discovered Android or AOA USB device.
type USBDeviceInfo struct {
	Serial  string
	VID     uint16
	PID     uint16
	Bus     uint8
	Address uint8
	InAOA   bool
}

// EndpointDesc represents a parsed USB endpoint descriptor.
type EndpointDesc struct {
	Address       uint8
	Attributes    uint8
	MaxPacketSize uint16
}

// InterfaceDesc represents a parsed USB interface altsetting descriptor.
type InterfaceDesc struct {
	Number    uint8
	Alt       uint8
	Class     uint8
	SubClass  uint8
	Protocol  uint8
	Endpoints []EndpointDesc
}

// EndpointPair identifies the bulk IN and OUT endpoints on AOA interface 0.
type EndpointPair struct {
	Interface    uint8
	In           uint8
	Out          uint8
	InMaxPacket  uint16
	OutMaxPacket uint16
}

// IsAOAPID reports whether vid and pid correspond to Google's AOA PID range (0x2D00..0x2D05).
func IsAOAPID(vid, pid uint16) bool {
	return transport.IsAOAEnumerated(vid, pid)
}

// IsKnownAndroidVendor reports whether vid is a recognized Android OEM USB Vendor ID.
func IsKnownAndroidVendor(vid uint16) bool {
	return slices.Contains(knownAndroidVendors, vid)
}

// HasAndroidInterface reports whether any interface descriptor matches ADB (ff/42/01) or PTP/MTP (06/01/01).
func HasAndroidInterface(ifaces []InterfaceDesc) bool {
	for _, ifc := range ifaces {
		if ifc.Class == adbInterfaceClass && ifc.SubClass == adbInterfaceSubClass && ifc.Protocol == adbInterfaceProtocol {
			return true
		}
		if ifc.Class == ptpMTPInterfaceClass && ifc.SubClass == 0x01 && ifc.Protocol == 0x01 {
			return true
		}
	}
	return false
}

// ParseAOAProtocolVersion decodes the 2-byte little-endian AOA protocol version returned by GET_PROTOCOL (51).
func ParseAOAProtocolVersion(data []byte) (uint16, error) {
	if len(data) < 2 {
		return 0, fmt.Errorf("%w: short response (%d bytes)", ErrProtocolSupport, len(data))
	}
	ver := binary.LittleEndian.Uint16(data[:2])
	if ver < 1 {
		return 0, fmt.Errorf("%w: version %d", ErrProtocolSupport, ver)
	}
	return ver, nil
}

// AccessoryStrings returns the six AOA SEND_STRING (52) values indexed 0..5.
func AccessoryStrings(serial string) [6]string {
	s := strings.TrimSpace(serial)
	if s == "" {
		s = "TetherX"
	}
	return [6]string{
		StringManufacturer: "TetherX",
		StringModel:        "TetherX Bridge",
		StringDescription:  "Open USB Tethering",
		StringVersion:      "1.0",
		StringURI:          "https://github.com/tetherx/tetherx",
		StringSerial:       s,
	}
}

// FindBulkEndpoints locates the bulk IN and bulk OUT endpoints on interface 0.
func FindBulkEndpoints(ifaces []InterfaceDesc) (EndpointPair, error) {
	for _, ifc := range ifaces {
		if ifc.Number != 0 {
			continue
		}
		var pair EndpointPair
		pair.Interface = ifc.Number
		var haveIn, haveOut bool
		for _, ep := range ifc.Endpoints {
			if (ep.Attributes & endpointTransferMask) != endpointTransferBulk {
				continue
			}
			switch ep.Address & endpointDirMask {
			case endpointDirIn:
				if !haveIn {
					pair.In = ep.Address
					pair.InMaxPacket = ep.MaxPacketSize
					haveIn = true
				}
			case endpointDirOut:
				if !haveOut {
					pair.Out = ep.Address
					pair.OutMaxPacket = ep.MaxPacketSize
					haveOut = true
				}
			}
		}
		if haveIn && haveOut {
			return pair, nil
		}
	}
	return EndpointPair{}, ErrNoBulkEndpoints
}

// ToDeviceEvents converts USB device snapshots into transport.DeviceEvent slices.
func ToDeviceEvents(devs []USBDeviceInfo) []transport.DeviceEvent {
	out := make([]transport.DeviceEvent, 0, len(devs))
	for _, d := range devs {
		state := "usb"
		if d.InAOA {
			state = "aoa"
		}
		out = append(out, transport.DeviceEvent{
			Serial: d.Serial,
			State:  state,
			Kind:   transport.KindAOA,
		})
	}
	slices.SortFunc(out, func(a, b transport.DeviceEvent) int {
		return strings.Compare(a.Serial, b.Serial)
	})
	return out
}

func snapshotsEqual(a, b []USBDeviceInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
