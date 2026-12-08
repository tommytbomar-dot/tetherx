//go:build aoa

package aoa

/*
#cgo LDFLAGS: -lusb-1.0
#include <libusb-1.0/libusb.h>
#include <stdlib.h>
#include <stdint.h>
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/tetherx/tetherx/internal/transport"
)

// Supported reports whether USB AOA libusb-1.0 support was compiled into this binary.
func Supported() bool {
	return true
}

// Watcher polls libusb-1.0 for Android and AOA USB devices.
type Watcher struct {
	pollInterval time.Duration
}

// NewWatcher validates libusb-1.0 initialization and returns a USB AOA transport.Watcher.
func NewWatcher() (transport.Watcher, error) {
	var usbCtx *C.libusb_context
	if rc := C.libusb_init(&usbCtx); rc != 0 {
		return nil, libusbError("libusb_init", rc)
	}
	C.libusb_exit(usbCtx)
	return &Watcher{pollInterval: DefaultPollInterval}, nil
}

// Events implements transport.Watcher by emitting device state snapshots until ctx is canceled.
func (w *Watcher) Events(ctx context.Context) (<-chan []transport.DeviceEvent, error) {
	infoCh, err := w.USBDevices(ctx)
	if err != nil {
		return nil, err
	}
	ch := make(chan []transport.DeviceEvent, 8)
	go func() {
		defer close(ch)
		for devs := range infoCh {
			ev := ToDeviceEvents(devs)
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// USBDevices emits detailed USB device snapshots (including VID/PID/InAOA) on changes until ctx is canceled.
func (w *Watcher) USBDevices(ctx context.Context) (<-chan []USBDeviceInfo, error) {
	var usbCtx *C.libusb_context
	if rc := C.libusb_init(&usbCtx); rc != 0 {
		return nil, libusbError("libusb_init", rc)
	}
	interval := w.pollInterval
	if interval <= 0 {
		interval = DefaultPollInterval
	}

	ch := make(chan []USBDeviceInfo, 8)
	go func() {
		defer close(ch)
		defer C.libusb_exit(usbCtx)

		var prev []USBDeviceInfo
		first := true
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			devs, err := scanWithContext(usbCtx)
			if err == nil && (first || !snapshotsEqual(prev, devs)) {
				first = false
				prev = devs
				cp := make([]USBDeviceInfo, len(devs))
				copy(cp, devs)
				select {
				case ch <- cp:
				case <-ctx.Done():
					return
				}
			}

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return ch, nil
}

// Scan enumerates currently attached Android and AOA USB devices.
func Scan(ctx context.Context) ([]USBDeviceInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var usbCtx *C.libusb_context
	if rc := C.libusb_init(&usbCtx); rc != 0 {
		return nil, libusbError("libusb_init", rc)
	}
	defer C.libusb_exit(usbCtx)
	return scanWithContext(usbCtx)
}

func scanWithContext(usbCtx *C.libusb_context) ([]USBDeviceInfo, error) {
	var list **C.libusb_device
	cnt := C.libusb_get_device_list(usbCtx, &list)
	if cnt < 0 {
		return nil, libusbError("libusb_get_device_list", C.int(cnt))
	}
	defer C.libusb_free_device_list(list, 1)

	devs := unsafe.Slice(list, int(cnt))
	out := make([]USBDeviceInfo, 0, len(devs))
	for _, dev := range devs {
		var desc C.struct_libusb_device_descriptor
		if C.libusb_get_device_descriptor(dev, &desc) != 0 {
			continue
		}
		if desc.bDeviceClass == C.LIBUSB_CLASS_HUB {
			continue
		}
		vid := uint16(desc.idVendor)
		pid := uint16(desc.idProduct)
		inAOA := IsAOAPID(vid, pid)

		if !inAOA && !IsKnownAndroidVendor(vid) {
			ifaces := readConfigInterfaces(dev)
			if !HasAndroidInterface(ifaces) {
				continue
			}
		}

		bus := uint8(C.libusb_get_bus_number(dev))
		addr := uint8(C.libusb_get_device_address(dev))
		serial := readSerial(dev, &desc)
		if serial == "" {
			serial = fmt.Sprintf("usb-%03d-%03d", bus, addr)
		}

		out = append(out, USBDeviceInfo{
			Serial:  serial,
			VID:     vid,
			PID:     pid,
			Bus:     bus,
			Address: addr,
			InAOA:   inAOA,
		})
	}
	slices.SortFunc(out, func(a, b USBDeviceInfo) int {
		return strings.Compare(a.Serial, b.Serial)
	})
	return out, nil
}

// SwitchToAOA performs the AOA v1/v2 control handshake (GET_PROTOCOL, SEND_STRING, START)
// on the attached USB device matching serial.
func SwitchToAOA(ctx context.Context, serial string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var usbCtx *C.libusb_context
	if rc := C.libusb_init(&usbCtx); rc != 0 {
		return libusbError("libusb_init", rc)
	}
	defer C.libusb_exit(usbCtx)

	var list **C.libusb_device
	cnt := C.libusb_get_device_list(usbCtx, &list)
	if cnt < 0 {
		return libusbError("libusb_get_device_list", C.int(cnt))
	}
	defer C.libusb_free_device_list(list, 1)

	devs := unsafe.Slice(list, int(cnt))
	for _, dev := range devs {
		var desc C.struct_libusb_device_descriptor
		if C.libusb_get_device_descriptor(dev, &desc) != 0 {
			continue
		}
		if desc.bDeviceClass == C.LIBUSB_CLASS_HUB {
			continue
		}
		vid := uint16(desc.idVendor)
		pid := uint16(desc.idProduct)
		inAOA := IsAOAPID(vid, pid)
		if !inAOA && !IsKnownAndroidVendor(vid) {
			if !HasAndroidInterface(readConfigInterfaces(dev)) {
				continue
			}
		}

		bus := uint8(C.libusb_get_bus_number(dev))
		addr := uint8(C.libusb_get_device_address(dev))
		devSerial := readSerial(dev, &desc)
		fallbackSerial := fmt.Sprintf("usb-%03d-%03d", bus, addr)
		if serial != "" && devSerial != serial && fallbackSerial != serial {
			continue
		}
		if inAOA {
			return nil
		}

		var handle *C.libusb_device_handle
		if rc := C.libusb_open(dev, &handle); rc != 0 || handle == nil {
			return libusbError("libusb_open", rc)
		}
		defer C.libusb_close(handle)

		timeoutMs := controlTimeoutMs(ctx)
		var protoBuf [2]byte
		rc := C.libusb_control_transfer(
			handle,
			C.uint8_t(ReqTypeInVendor),
			C.uint8_t(ReqGetProtocol),
			0,
			0,
			(*C.uchar)(unsafe.Pointer(&protoBuf[0])),
			2,
			timeoutMs,
		)
		if rc < 0 {
			return libusbError("AOA GET_PROTOCOL", rc)
		}
		if _, err := ParseAOAProtocolVersion(protoBuf[:int(rc)]); err != nil {
			return err
		}

		effSerial := devSerial
		if effSerial == "" {
			effSerial = serial
		}
		strs := AccessoryStrings(effSerial)
		for idx, val := range strs {
			if err := ctx.Err(); err != nil {
				return err
			}
			cstr := append([]byte(val), 0)
			rc = C.libusb_control_transfer(
				handle,
				C.uint8_t(ReqTypeOutVendor),
				C.uint8_t(ReqSendString),
				0,
				C.uint16_t(idx),
				(*C.uchar)(unsafe.Pointer(&cstr[0])),
				C.uint16_t(len(cstr)),
				controlTimeoutMs(ctx),
			)
			if rc < 0 {
				return libusbError(fmt.Sprintf("AOA SEND_STRING[%d]", idx), rc)
			}
		}

		rc = C.libusb_control_transfer(
			handle,
			C.uint8_t(ReqTypeOutVendor),
			C.uint8_t(ReqStart),
			0,
			0,
			nil,
			0,
			controlTimeoutMs(ctx),
		)
		if rc < 0 {
			return libusbError("AOA START", rc)
		}
		return nil
	}

	return ErrDeviceNotFound
}

// Open opens an already-enumerated AOA device (VID 0x18D1, PID 0x2D00..0x2D05),
// claims interface 0, discovers its bulk IN/OUT endpoints, and returns a transport.Link.
func Open(ctx context.Context, serial string) (transport.Link, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var usbCtx *C.libusb_context
	if rc := C.libusb_init(&usbCtx); rc != 0 {
		return nil, libusbError("libusb_init", rc)
	}
	keepCtx := false
	defer func() {
		if !keepCtx {
			C.libusb_exit(usbCtx)
		}
	}()

	var list **C.libusb_device
	cnt := C.libusb_get_device_list(usbCtx, &list)
	if cnt < 0 {
		return nil, libusbError("libusb_get_device_list", C.int(cnt))
	}
	defer C.libusb_free_device_list(list, 1)

	devs := unsafe.Slice(list, int(cnt))
	for _, dev := range devs {
		var desc C.struct_libusb_device_descriptor
		if C.libusb_get_device_descriptor(dev, &desc) != 0 {
			continue
		}
		vid := uint16(desc.idVendor)
		pid := uint16(desc.idProduct)
		if !IsAOAPID(vid, pid) {
			continue
		}

		bus := uint8(C.libusb_get_bus_number(dev))
		addr := uint8(C.libusb_get_device_address(dev))
		devSerial := readSerial(dev, &desc)
		fallbackSerial := fmt.Sprintf("usb-%03d-%03d", bus, addr)
		if serial != "" && devSerial != serial && fallbackSerial != serial {
			continue
		}
		matchedSerial := devSerial
		if matchedSerial == "" {
			if serial != "" {
				matchedSerial = serial
			} else {
				matchedSerial = fallbackSerial
			}
		}

		pair, err := FindBulkEndpoints(readConfigInterfaces(dev))
		if err != nil {
			return nil, err
		}

		var handle *C.libusb_device_handle
		if rc := C.libusb_open(dev, &handle); rc != 0 || handle == nil {
			return nil, libusbError("libusb_open", rc)
		}
		keepHandle := false
		defer func() {
			if !keepHandle {
				C.libusb_close(handle)
			}
		}()

		_ = C.libusb_set_auto_detach_kernel_driver(handle, 1)
		if rc := C.libusb_claim_interface(handle, C.int(pair.Interface)); rc != 0 {
			return nil, libusbError("libusb_claim_interface", rc)
		}

		rxC := C.malloc(C.size_t(DefaultBulkBufferSize))
		txC := C.malloc(C.size_t(DefaultBulkBufferSize))
		if rxC == nil || txC == nil {
			if rxC != nil {
				C.free(rxC)
			}
			if txC != nil {
				C.free(txC)
			}
			_ = C.libusb_release_interface(handle, C.int(pair.Interface))
			return nil, errors.New("aoa: out of memory allocating 64 KiB bulk buffers")
		}

		keepCtx = true
		keepHandle = true
		return &aoaLink{
			ctx:    usbCtx,
			handle: handle,
			serial: matchedSerial,
			iface:  pair.Interface,
			inEP:   pair.In,
			outEP:  pair.Out,
			rxC:    rxC,
			txC:    txC,
			rxBuf:  unsafe.Slice((*byte)(rxC), DefaultBulkBufferSize),
			txBuf:  unsafe.Slice((*byte)(txC), DefaultBulkBufferSize),
		}, nil
	}

	return nil, ErrDeviceNotFound
}

// Connect opens an AOA link for serial, switching the device into AOA mode first if needed
// and waiting for USB re-enumeration.
func Connect(ctx context.Context, serial string) (transport.Link, error) {
	link, err := Open(ctx, serial)
	if err == nil || !errors.Is(err, ErrDeviceNotFound) {
		return link, err
	}

	if err := SwitchToAOA(ctx, serial); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(DefaultReenumTimeout)
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	for {
		link, err = Open(ctx, serial)
		if err == nil {
			return link, nil
		}
		if !errors.Is(err, ErrDeviceNotFound) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("aoa: timed out waiting for %q to re-enumerate in AOA mode", serial)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

type aoaLink struct {
	ctx    *C.libusb_context
	handle *C.libusb_device_handle
	serial string
	iface  uint8
	inEP   uint8
	outEP  uint8

	closed atomic.Bool

	readMu sync.Mutex
	rxC    unsafe.Pointer
	rxBuf  []byte
	rxOff  int
	rxLen  int

	writeMu sync.Mutex
	txC     unsafe.Pointer
	txBuf   []byte
}

var _ transport.Link = (*aoaLink)(nil)

func (l *aoaLink) Kind() transport.Kind {
	return transport.KindAOA
}

func (l *aoaLink) Serial() string {
	return l.serial
}

func (l *aoaLink) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if l.closed.Load() {
		return 0, io.EOF
	}

	l.readMu.Lock()
	defer l.readMu.Unlock()

	if l.closed.Load() || l.handle == nil {
		return 0, io.EOF
	}
	if l.rxOff < l.rxLen {
		n := copy(p, l.rxBuf[l.rxOff:l.rxLen])
		l.rxOff += n
		return n, nil
	}

	timeoutMs := C.uint(DefaultBulkReadSliceTimeout.Milliseconds())
	for !l.closed.Load() {
		var transferred C.int
		rc := C.libusb_bulk_transfer(
			l.handle,
			C.uchar(l.inEP),
			(*C.uchar)(l.rxC),
			C.int(len(l.rxBuf)),
			&transferred,
			timeoutMs,
		)
		if transferred > 0 {
			l.rxOff = 0
			l.rxLen = int(transferred)
			n := copy(p, l.rxBuf[:l.rxLen])
			l.rxOff = n
			return n, nil
		}
		switch rc {
		case C.LIBUSB_SUCCESS, C.LIBUSB_ERROR_TIMEOUT, C.LIBUSB_ERROR_INTERRUPTED:
			continue
		case C.LIBUSB_ERROR_NO_DEVICE:
			return 0, io.EOF
		default:
			return 0, libusbError("libusb_bulk_transfer(IN)", rc)
		}
	}
	return 0, io.EOF
}

func (l *aoaLink) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if l.closed.Load() {
		return 0, io.ErrClosedPipe
	}

	l.writeMu.Lock()
	defer l.writeMu.Unlock()

	if l.closed.Load() || l.handle == nil {
		return 0, io.ErrClosedPipe
	}

	total := 0
	timeoutMs := C.uint(DefaultBulkWriteTimeout.Milliseconds())
	for total < len(p) {
		if l.closed.Load() {
			return total, io.ErrClosedPipe
		}
		chunk := p[total:]
		if len(chunk) > len(l.txBuf) {
			chunk = chunk[:len(l.txBuf)]
		}
		copy(l.txBuf, chunk)

		var transferred C.int
		rc := C.libusb_bulk_transfer(
			l.handle,
			C.uchar(l.outEP),
			(*C.uchar)(l.txC),
			C.int(len(chunk)),
			&transferred,
			timeoutMs,
		)
		if transferred > 0 {
			total += int(transferred)
		}
		if rc != C.LIBUSB_SUCCESS {
			if rc == C.LIBUSB_ERROR_INTERRUPTED {
				continue
			}
			return total, libusbError("libusb_bulk_transfer(OUT)", rc)
		}
		if transferred == 0 {
			return total, errors.New("aoa: zero-length bulk write")
		}
	}
	return total, nil
}

func (l *aoaLink) Close() error {
	if l.closed.Swap(true) {
		return nil
	}
	l.readMu.Lock()
	l.writeMu.Lock()
	defer l.readMu.Unlock()
	defer l.writeMu.Unlock()

	if l.handle != nil {
		_ = C.libusb_release_interface(l.handle, C.int(l.iface))
		C.libusb_close(l.handle)
		l.handle = nil
	}
	if l.ctx != nil {
		C.libusb_exit(l.ctx)
		l.ctx = nil
	}
	if l.rxC != nil {
		C.free(l.rxC)
		l.rxC = nil
		l.rxBuf = nil
	}
	if l.txC != nil {
		C.free(l.txC)
		l.txC = nil
		l.txBuf = nil
	}
	return nil
}

func readConfigInterfaces(dev *C.libusb_device) []InterfaceDesc {
	var cfg *C.struct_libusb_config_descriptor
	if rc := C.libusb_get_active_config_descriptor(dev, &cfg); rc != 0 || cfg == nil {
		return nil
	}
	defer C.libusb_free_config_descriptor(cfg)

	numIfaces := int(cfg.bNumInterfaces)
	if numIfaces <= 0 || cfg._interface == nil {
		return nil
	}
	cIfaces := unsafe.Slice(cfg._interface, numIfaces)
	out := make([]InterfaceDesc, 0, numIfaces)
	for _, ci := range cIfaces {
		nAlt := int(ci.num_altsetting)
		if nAlt <= 0 || ci.altsetting == nil {
			continue
		}
		alts := unsafe.Slice(ci.altsetting, nAlt)
		for _, alt := range alts {
			ifc := InterfaceDesc{
				Number:   uint8(alt.bInterfaceNumber),
				Alt:      uint8(alt.bAlternateSetting),
				Class:    uint8(alt.bInterfaceClass),
				SubClass: uint8(alt.bInterfaceSubClass),
				Protocol: uint8(alt.bInterfaceProtocol),
			}
			nEP := int(alt.bNumEndpoints)
			if nEP > 0 && alt.endpoint != nil {
				eps := unsafe.Slice(alt.endpoint, nEP)
				ifc.Endpoints = make([]EndpointDesc, 0, nEP)
				for _, ep := range eps {
					ifc.Endpoints = append(ifc.Endpoints, EndpointDesc{
						Address:       uint8(ep.bEndpointAddress),
						Attributes:    uint8(ep.bmAttributes),
						MaxPacketSize: uint16(ep.wMaxPacketSize),
					})
				}
			}
			out = append(out, ifc)
		}
	}
	return out
}

func readSerial(dev *C.libusb_device, desc *C.struct_libusb_device_descriptor) string {
	if desc.iSerialNumber == 0 {
		return ""
	}
	var handle *C.libusb_device_handle
	if rc := C.libusb_open(dev, &handle); rc != 0 || handle == nil {
		return ""
	}
	defer C.libusb_close(handle)

	var buf [256]byte
	n := C.libusb_get_string_descriptor_ascii(
		handle,
		desc.iSerialNumber,
		(*C.uchar)(unsafe.Pointer(&buf[0])),
		C.int(len(buf)),
	)
	if n <= 0 {
		return ""
	}
	return strings.TrimSpace(string(buf[:int(n)]))
}

func controlTimeoutMs(ctx context.Context) C.uint {
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return 1
		}
		if rem < DefaultControlTimeout {
			return C.uint(rem.Milliseconds())
		}
	}
	return C.uint(DefaultControlTimeout.Milliseconds())
}

func libusbError(op string, code C.int) error {
	name := C.GoString(C.libusb_error_name(code))
	return fmt.Errorf("aoa: %s: %s (%d)", op, name, int(code))
}
