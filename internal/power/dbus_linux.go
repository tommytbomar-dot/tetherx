//go:build linux

package power

// A minimal D-Bus system-bus client: EXTERNAL auth, unix-fd passing, method
// calls with string arguments, and signal delivery. Just enough for logind
// Inhibit (returns a fd) and the PrepareForSleep signal, without a new module
// dependency.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	msgMethodCall   = 1
	msgMethodReturn = 2
	msgError        = 3
	msgSignal       = 4

	fieldPath        = 1
	fieldInterface   = 2
	fieldMember      = 3
	fieldErrorName   = 4
	fieldReplySerial = 5
	fieldDestination = 6
	fieldSender      = 7
	fieldSignature   = 8
	fieldUnixFDs     = 9

	maxMsgSize = 64 << 20
)

type dbusMsg struct {
	typ         byte
	serial      uint32
	path        string
	iface       string
	member      string
	errName     string
	replySerial uint32
	sig         string
	nfds        uint32
	order       binary.ByteOrder
	body        []byte
	fds         []*os.File
}

type dbusConn struct {
	c       *net.UnixConn
	wmu     sync.Mutex
	mu      sync.Mutex
	serial  uint32
	pending map[uint32]chan *dbusMsg
	signals chan *dbusMsg
	done    chan struct{}
	err     error
}

func systemBusPath() string {
	if a := os.Getenv("DBUS_SYSTEM_BUS_ADDRESS"); strings.HasPrefix(a, "unix:path=") {
		p := strings.TrimPrefix(a, "unix:path=")
		if i := strings.IndexByte(p, ','); i >= 0 {
			p = p[:i]
		}
		return p
	}
	return "/run/dbus/system_bus_socket"
}

func dialSystemBus(ctx context.Context) (*dbusConn, error) {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", systemBusPath())
	if err != nil {
		return nil, err
	}
	uc := nc.(*net.UnixConn)
	_ = uc.SetDeadline(time.Now().Add(10 * time.Second))
	if err := dbusAuth(uc); err != nil {
		_ = uc.Close()
		return nil, err
	}
	_ = uc.SetDeadline(time.Time{})
	c := &dbusConn{c: uc, pending: map[uint32]chan *dbusMsg{}, signals: make(chan *dbusMsg, 16), done: make(chan struct{})}
	go c.readLoop()
	if _, err := c.call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "Hello"); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func dbusAuth(c *net.UnixConn) error {
	readLine := func() (string, error) {
		var b []byte
		one := make([]byte, 1)
		for len(b) < 4096 {
			if _, err := c.Read(one); err != nil {
				return "", err
			}
			b = append(b, one[0])
			if bytes.HasSuffix(b, []byte("\r\n")) {
				return string(b[:len(b)-2]), nil
			}
		}
		return "", errors.New("dbus auth: line too long")
	}
	uid := hex.EncodeToString([]byte(strconv.Itoa(os.Getuid())))
	if _, err := c.Write([]byte("\x00AUTH EXTERNAL " + uid + "\r\n")); err != nil {
		return err
	}
	if l, err := readLine(); err != nil || !strings.HasPrefix(l, "OK ") {
		return fmt.Errorf("dbus auth rejected: %q %v", l, err)
	}
	if _, err := c.Write([]byte("NEGOTIATE_UNIX_FD\r\n")); err != nil {
		return err
	}
	if l, err := readLine(); err != nil || !strings.HasPrefix(l, "AGREE_UNIX_FD") {
		return fmt.Errorf("dbus: unix fd passing refused: %q %v", l, err)
	}
	_, err := c.Write([]byte("BEGIN\r\n"))
	return err
}

func (c *dbusConn) close() {
	_ = c.c.Close()
}

func (c *dbusConn) readLoop() {
	var buf []byte
	var fds []int
	rb := make([]byte, 64<<10)
	oob := make([]byte, unix.CmsgSpace(4*64))
	fail := func(err error) {
		c.mu.Lock()
		c.err = err
		for s, ch := range c.pending {
			close(ch)
			delete(c.pending, s)
		}
		c.mu.Unlock()
		for _, fd := range fds {
			_ = unix.Close(fd)
		}
		close(c.done)
		_ = c.c.Close()
	}
	for {
		n, oobn, _, _, err := c.c.ReadMsgUnix(rb, oob)
		if oobn > 0 {
			if cms, perr := unix.ParseSocketControlMessage(oob[:oobn]); perr == nil {
				for _, cm := range cms {
					if got, rerr := unix.ParseUnixRights(&cm); rerr == nil {
						for _, fd := range got {
							unix.CloseOnExec(fd)
						}
						fds = append(fds, got...)
					}
				}
			}
		}
		if n > 0 {
			buf = append(buf, rb[:n]...)
		}
		if err != nil {
			fail(err)
			return
		}
		for {
			m, used, derr := decodeMsg(buf)
			if derr != nil {
				fail(derr)
				return
			}
			if m == nil {
				break
			}
			buf = buf[used:]
			for i := uint32(0); i < m.nfds && len(fds) > 0; i++ {
				m.fds = append(m.fds, os.NewFile(uintptr(fds[0]), "dbus-fd"))
				fds = fds[1:]
			}
			c.dispatch(m)
		}
	}
}

func (c *dbusConn) dispatch(m *dbusMsg) {
	switch m.typ {
	case msgMethodReturn, msgError:
		c.mu.Lock()
		ch := c.pending[m.replySerial]
		delete(c.pending, m.replySerial)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
			return
		}
	case msgSignal:
		select {
		case c.signals <- m:
			return
		default:
		}
	}
	for _, f := range m.fds {
		_ = f.Close()
	}
}

// call sends a method call with string arguments and waits for the reply.
func (c *dbusConn) call(ctx context.Context, dest, path, iface, member string, args ...string) (*dbusMsg, error) {
	ch := make(chan *dbusMsg, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.serial++
	serial := c.serial
	c.pending[serial] = ch
	c.mu.Unlock()

	raw := encodeCall(serial, dest, path, iface, member, args)
	c.wmu.Lock()
	_, err := c.c.Write(raw)
	c.wmu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, serial)
		c.mu.Unlock()
		return nil, err
	}
	select {
	case m, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("dbus connection closed: %v", c.err)
		}
		if m.typ == msgError {
			for _, f := range m.fds {
				_ = f.Close()
			}
			text := m.errName
			if m.sig != "" && m.sig[0] == 's' {
				if s, _, err := readString(m.body, 0, m.order); err == nil {
					text += ": " + s
				}
			}
			return nil, errors.New(text)
		}
		return m, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, serial)
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("dbus connection closed: %v", c.err)
	}
}

// --- wire format (little-endian out, either endianness in) ---

type enc struct{ b []byte }

func (e *enc) align(n int) {
	for len(e.b)%n != 0 {
		e.b = append(e.b, 0)
	}
}
func (e *enc) u32(v uint32) { e.align(4); e.b = binary.LittleEndian.AppendUint32(e.b, v) }
func (e *enc) str(s string) { e.u32(uint32(len(s))); e.b = append(e.b, s...); e.b = append(e.b, 0) }
func (e *enc) sig(s string) {
	e.b = append(e.b, byte(len(s)))
	e.b = append(e.b, s...)
	e.b = append(e.b, 0)
}

func encodeCall(serial uint32, dest, path, iface, member string, args []string) []byte {
	var body enc
	for _, a := range args {
		body.str(a)
	}
	var e enc
	e.b = append(e.b, 'l', msgMethodCall, 0, 1)
	e.u32(uint32(len(body.b)))
	e.u32(serial)
	lenAt := len(e.b)
	e.u32(0)
	e.align(8)
	start := len(e.b)
	field := func(code byte, sigc, val string) {
		e.align(8)
		e.b = append(e.b, code)
		e.sig(sigc)
		if sigc == "g" {
			e.sig(val)
		} else {
			e.str(val)
		}
	}
	field(fieldPath, "o", path)
	if iface != "" {
		field(fieldInterface, "s", iface)
	}
	field(fieldMember, "s", member)
	field(fieldDestination, "s", dest)
	if len(args) > 0 {
		field(fieldSignature, "g", strings.Repeat("s", len(args)))
	}
	binary.LittleEndian.PutUint32(e.b[lenAt:], uint32(len(e.b)-start))
	e.align(8)
	return append(e.b, body.b...)
}

func pad(off, n int) int { return (off + n - 1) / n * n }

func readString(b []byte, off int, order binary.ByteOrder) (string, int, error) {
	off = pad(off, 4)
	if off+4 > len(b) {
		return "", 0, errors.New("dbus: short string")
	}
	n := int(order.Uint32(b[off:]))
	off += 4
	if n < 0 || off+n+1 > len(b) {
		return "", 0, errors.New("dbus: bad string length")
	}
	return string(b[off : off+n]), off + n + 1, nil
}

func readSig(b []byte, off int) (string, int, error) {
	if off >= len(b) {
		return "", 0, errors.New("dbus: short signature")
	}
	n := int(b[off])
	off++
	if off+n+1 > len(b) {
		return "", 0, errors.New("dbus: bad signature length")
	}
	return string(b[off : off+n]), off + n + 1, nil
}

// decodeMsg parses one message from b; it returns (nil, 0, nil) when b holds
// only part of a message.
func decodeMsg(b []byte) (*dbusMsg, int, error) {
	if len(b) < 16 {
		return nil, 0, nil
	}
	var order binary.ByteOrder
	switch b[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return nil, 0, fmt.Errorf("dbus: bad endianness %q", b[0])
	}
	bodyLen := int(order.Uint32(b[4:]))
	fieldsLen := int(order.Uint32(b[12:]))
	if bodyLen < 0 || fieldsLen < 0 || bodyLen > maxMsgSize || fieldsLen > maxMsgSize {
		return nil, 0, errors.New("dbus: message too large")
	}
	bodyStart := pad(16+fieldsLen, 8)
	total := bodyStart + bodyLen
	if len(b) < total {
		return nil, 0, nil
	}
	m := &dbusMsg{typ: b[1], serial: order.Uint32(b[8:]), order: order}
	hdr := b[:16+fieldsLen]
	off := 16
	for off < len(hdr) {
		off = pad(off, 8)
		if off >= len(hdr) {
			break
		}
		code := hdr[off]
		sigc, next, err := readSig(hdr, off+1)
		if err != nil {
			return nil, 0, err
		}
		off = next
		switch sigc {
		case "s", "o":
			var v string
			if v, off, err = readString(hdr, off, order); err != nil {
				return nil, 0, err
			}
			switch code {
			case fieldPath:
				m.path = v
			case fieldInterface:
				m.iface = v
			case fieldMember:
				m.member = v
			case fieldErrorName:
				m.errName = v
			}
		case "g":
			var v string
			if v, off, err = readSig(hdr, off); err != nil {
				return nil, 0, err
			}
			if code == fieldSignature {
				m.sig = v
			}
		case "u":
			off = pad(off, 4)
			if off+4 > len(hdr) {
				return nil, 0, errors.New("dbus: short header field")
			}
			v := order.Uint32(hdr[off:])
			off += 4
			switch code {
			case fieldReplySerial:
				m.replySerial = v
			case fieldUnixFDs:
				m.nfds = v
			}
		default:
			return nil, 0, fmt.Errorf("dbus: unexpected header field type %q", sigc)
		}
	}
	m.body = append([]byte(nil), b[bodyStart:total]...)
	return m, total, nil
}
