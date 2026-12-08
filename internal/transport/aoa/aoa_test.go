package aoa

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tetherx/tetherx/internal/transport"
)

func TestAOAConstantsAndPIDRange(t *testing.T) {
	for pid := uint16(0x2D00); pid <= 0x2D05; pid++ {
		if !IsAOAPID(0x18D1, pid) {
			t.Fatalf("expected 0x18D1:%04x to match AOA PID range", pid)
		}
	}
	for _, tc := range []struct {
		vid, pid uint16
	}{
		{0x18D1, 0x2CFF},
		{0x18D1, 0x2D06},
		{0x18D1, 0x4EE7},
		{0x04E8, 0x2D00},
	} {
		if IsAOAPID(tc.vid, tc.pid) {
			t.Fatalf("unexpected AOA match for %04x:%04x", tc.vid, tc.pid)
		}
	}
}

func TestParseAOAProtocolVersion(t *testing.T) {
	if v, err := ParseAOAProtocolVersion([]byte{0x01, 0x00}); err != nil || v != 1 {
		t.Fatalf("v1 parse failed: v=%d err=%v", v, err)
	}
	if v, err := ParseAOAProtocolVersion([]byte{0x02, 0x00}); err != nil || v != 2 {
		t.Fatalf("v2 parse failed: v=%d err=%v", v, err)
	}
	if _, err := ParseAOAProtocolVersion([]byte{0x00, 0x00}); !errors.Is(err, ErrProtocolSupport) {
		t.Fatalf("expected ErrProtocolSupport for version 0, got %v", err)
	}
	if _, err := ParseAOAProtocolVersion([]byte{0x01}); !errors.Is(err, ErrProtocolSupport) {
		t.Fatalf("expected ErrProtocolSupport for short buffer, got %v", err)
	}
}

func TestAccessoryStrings(t *testing.T) {
	got := AccessoryStrings("TETHERX-TEST01")
	want := [6]string{
		"TetherX",
		"TetherX Bridge",
		"Open USB Tethering",
		"1.0",
		"https://github.com/tetherx/tetherx",
		"TETHERX-TEST01",
	}
	if got != want {
		t.Fatalf("AccessoryStrings() = %#v, want %#v", got, want)
	}

	def := AccessoryStrings("  ")
	if def[StringSerial] != "TetherX" {
		t.Fatalf("expected non-empty default serial, got %q", def[StringSerial])
	}
}

func TestFindBulkEndpoints(t *testing.T) {
	ifaces := []InterfaceDesc{
		{
			Number: 1, // ADB interface, should be ignored when finding AOA interface 0
			Endpoints: []EndpointDesc{
				{Address: 0x83, Attributes: 0x02, MaxPacketSize: 512},
				{Address: 0x04, Attributes: 0x02, MaxPacketSize: 512},
			},
		},
		{
			Number: 0,
			Endpoints: []EndpointDesc{
				{Address: 0x81, Attributes: 0x03, MaxPacketSize: 64},  // interrupt IN (skip)
				{Address: 0x82, Attributes: 0x02, MaxPacketSize: 512}, // bulk IN
				{Address: 0x01, Attributes: 0x02, MaxPacketSize: 512}, // bulk OUT
			},
		},
	}

	pair, err := FindBulkEndpoints(ifaces)
	if err != nil {
		t.Fatalf("FindBulkEndpoints failed: %v", err)
	}
	if pair.Interface != 0 || pair.In != 0x82 || pair.Out != 0x01 || pair.InMaxPacket != 512 || pair.OutMaxPacket != 512 {
		t.Fatalf("unexpected endpoint pair: %+v", pair)
	}

	// Missing OUT endpoint on interface 0 must fail cleanly.
	_, err = FindBulkEndpoints([]InterfaceDesc{
		{
			Number: 0,
			Endpoints: []EndpointDesc{
				{Address: 0x82, Attributes: 0x02, MaxPacketSize: 512},
			},
		},
	})
	if !errors.Is(err, ErrNoBulkEndpoints) {
		t.Fatalf("expected ErrNoBulkEndpoints, got %v", err)
	}
}

func TestAndroidVendorAndInterfaceMatching(t *testing.T) {
	if !IsKnownAndroidVendor(0x18D1) || !IsKnownAndroidVendor(0x04E8) {
		t.Fatal("expected Google and Samsung to be recognized Android vendors")
	}
	if IsKnownAndroidVendor(0x046D) {
		t.Fatal("did not expect Logitech VID to match Android vendor list")
	}
	if !HasAndroidInterface([]InterfaceDesc{{Class: 0xFF, SubClass: 0x42, Protocol: 0x01}}) {
		t.Fatal("expected ADB interface ff/42/01 to match")
	}
	if !HasAndroidInterface([]InterfaceDesc{{Class: 0x06, SubClass: 0x01, Protocol: 0x01}}) {
		t.Fatal("expected MTP/PTP interface 06/01/01 to match")
	}
	if HasAndroidInterface([]InterfaceDesc{{Class: 0x03, SubClass: 0x01, Protocol: 0x02}}) {
		t.Fatal("did not expect HID mouse interface to match")
	}
}

func TestToDeviceEvents(t *testing.T) {
	events := ToDeviceEvents([]USBDeviceInfo{
		{Serial: "B", VID: 0x18D1, PID: 0x2D00, InAOA: true},
		{Serial: "A", VID: 0x18D1, PID: 0x4EE7, InAOA: false},
	})
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if events[0].Serial != "A" || events[0].State != "usb" || events[0].Kind != transport.KindAOA {
		t.Fatalf("unexpected first event: %+v", events[0])
	}
	if events[1].Serial != "B" || events[1].State != "aoa" || events[1].Kind != transport.KindAOA {
		t.Fatalf("unexpected second event: %+v", events[1])
	}
}

func TestBuildTagSupportBehavior(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	if !Supported() {
		if _, err := NewWatcher(); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("expected ErrUnsupported from NewWatcher without -tags aoa, got %v", err)
		}
		if _, err := Scan(ctx); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("expected ErrUnsupported from Scan without -tags aoa, got %v", err)
		}
		if err := SwitchToAOA(ctx, "NONE"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("expected ErrUnsupported from SwitchToAOA without -tags aoa, got %v", err)
		}
		if _, err := Open(ctx, "NONE"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("expected ErrUnsupported from Open without -tags aoa, got %v", err)
		}
		if _, err := Connect(ctx, "NONE"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("expected ErrUnsupported from Connect without -tags aoa, got %v", err)
		}
		return
	}

	w, err := NewWatcher()
	if err != nil {
		t.Fatalf("NewWatcher with -tags aoa failed: %v", err)
	}
	ch, err := w.Events(ctx)
	if err != nil {
		t.Fatalf("Watcher.Events failed: %v", err)
	}
	select {
	case _, ok := <-ch:
		if !ok {
			t.Fatal("watcher closed before emitting initial snapshot")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial AOA watcher snapshot")
	}

	if _, err := Open(ctx, "NONEXISTENT-AOA-SERIAL"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("expected ErrDeviceNotFound for missing serial, got %v", err)
	}
}
