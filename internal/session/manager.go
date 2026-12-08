package session

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"

	"github.com/tetherx/tetherx/internal/config"
)

// Manager tracks active multi-device TX sessions, selects the primary Forward Tether
// uplink with automatic failover, and routes Virtual LAN peer-to-peer packets.
type Manager struct {
	leases *config.LeaseStore

	mu          sync.RWMutex
	sessions    map[string]*Session
	order       []string
	byIP        map[netip.Addr]*Session
	primary     string
	inboundIPFn func(serial string, pkt []byte)
	onChange    func()
}

// NewManager creates a multi-device Session Manager backed by an optional LeaseStore.
func NewManager(leases *config.LeaseStore) *Manager {
	return &Manager{
		leases:   leases,
		sessions: make(map[string]*Session),
		byIP:     make(map[netip.Addr]*Session),
	}
}

// Register adds or replaces an active session by serial, assigns persistent LAN IPs
// when a LeaseStore is configured, and wires automatic failover on close/dead-link.
func (m *Manager) Register(s *Session) error {
	if s == nil {
		return errors.New("session manager: nil session")
	}
	if s.IsClosed() {
		return ErrSessionClosed
	}
	serial := s.Serial()
	if serial == "" {
		return errors.New("session manager: session missing serial")
	}

	v4, v6 := s.IPv4(), s.IPv6()
	if (!v4.IsValid() || !v6.IsValid()) && m.leases != nil {
		leaseKey := s.DeviceID()
		if leaseKey == "" {
			leaseKey = serial
		}
		allocV4, allocV6, err := m.leases.Allocate(leaseKey)
		if err != nil {
			return fmt.Errorf("allocate lease for %q: %w", leaseKey, err)
		}
		if !v4.IsValid() {
			v4 = allocV4.Unmap()
		}
		if !v6.IsValid() {
			v6 = allocV6.Unmap()
		}
		s.setAssignedIPs(v4, v6)
	}

	m.mu.Lock()
	if old, exists := m.sessions[serial]; exists {
		m.removeIPRefsLocked(old)
	} else {
		m.order = append(m.order, serial)
	}
	m.sessions[serial] = s
	if v4.IsValid() {
		m.byIP[v4.Unmap()] = s
	}
	if v6.IsValid() {
		m.byIP[v6.Unmap()] = s
	}
	inboundFn := m.inboundIPFn
	if m.primary == "" || !m.isForwardReadyLocked(m.primary) {
		if s.CanForward() {
			m.primary = serial
		}
	}
	onChange := m.onChange
	m.mu.Unlock()

	if inboundFn != nil {
		s.SetInboundIPHandler(func(pkt []byte) {
			inboundFn(serial, pkt)
		})
	}
	s.addOnClose(func() {
		m.handleSessionClosed(serial, s)
	})
	if onChange != nil {
		onChange()
	}
	return nil
}

// Unregister removes the session identified by serial and fails over the primary uplink if needed.
func (m *Manager) Unregister(serial string) {
	m.mu.Lock()
	s, ok := m.sessions[serial]
	if !ok {
		m.mu.Unlock()
		return
	}
	m.removeSessionLocked(serial, s)
	onChange := m.onChange
	m.mu.Unlock()

	if onChange != nil {
		onChange()
	}
}

func (m *Manager) handleSessionClosed(serial string, closedSess *Session) {
	m.mu.Lock()
	cur, ok := m.sessions[serial]
	if !ok || cur != closedSess {
		m.mu.Unlock()
		return
	}
	m.removeSessionLocked(serial, closedSess)
	onChange := m.onChange
	m.mu.Unlock()

	if onChange != nil {
		onChange()
	}
}

func (m *Manager) removeSessionLocked(serial string, s *Session) {
	delete(m.sessions, serial)
	m.order = slices.DeleteFunc(m.order, func(id string) bool {
		return id == serial
	})
	m.removeIPRefsLocked(s)
	if m.primary == serial {
		m.primary = m.pickNextForwardLocked()
	}
}

func (m *Manager) removeIPRefsLocked(s *Session) {
	for ip, target := range m.byIP {
		if target == s {
			delete(m.byIP, ip)
		}
	}
}

func (m *Manager) isForwardReadyLocked(serial string) bool {
	s, ok := m.sessions[serial]
	if !ok || s == nil {
		return false
	}
	return s.CanForward()
}

func (m *Manager) pickNextForwardLocked() string {
	for _, serial := range m.order {
		if m.isForwardReadyLocked(serial) {
			return serial
		}
	}
	return ""
}

// PrimaryForward returns the active primary Forward Tether session, failing over
// automatically if the previous primary is closed or no longer Forward-capable.
func (m *Manager) PrimaryForward() *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.primary != "" && m.isForwardReadyLocked(m.primary) {
		return m.sessions[m.primary]
	}
	m.primary = m.pickNextForwardLocked()
	if m.primary == "" {
		return nil
	}
	return m.sessions[m.primary]
}

// SetPrimary pins serial as the active primary Forward Tether uplink.
func (m *Manager) SetPrimary(serial string) error {
	m.mu.Lock()
	s, ok := m.sessions[serial]
	if !ok || s == nil || s.IsClosed() {
		m.mu.Unlock()
		return fmt.Errorf("session manager: device %q is not connected", serial)
	}
	if !s.CanForward() {
		m.mu.Unlock()
		return fmt.Errorf("session manager: device %q is not in forward mode", serial)
	}
	m.primary = serial
	onChange := m.onChange
	m.mu.Unlock()

	if onChange != nil {
		onChange()
	}
	return nil
}

// BySerial returns the registered session for serial, or nil if absent.
func (m *Manager) BySerial(serial string) *Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[serial]
}

// ByIP returns the registered session owning virtual LAN IP ip, or nil if none matches.
func (m *Manager) ByIP(ip netip.Addr) *Session {
	if !ip.IsValid() {
		return nil
	}
	ip = ip.Unmap()
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.byIP[ip]
}

// RouteLAN delivers a raw L3 packet directly to the peer session owning dstIP if
// dstIP is an active peer device in the Virtual LAN (and not srcSerial itself).
// Returns true if the packet was matched and dispatched to a peer session.
func (m *Manager) RouteLAN(srcSerial string, dstIP netip.Addr, pkt []byte) bool {
	if !dstIP.IsValid() || len(pkt) == 0 {
		return false
	}
	dstIP = dstIP.Unmap()

	m.mu.RLock()
	target := m.byIP[dstIP]
	m.mu.RUnlock()

	if target == nil || target.IsClosed() || !target.CanLAN() {
		return false
	}
	if srcSerial != "" && target.Serial() == srcSerial {
		return false
	}
	if err := target.SendIP(pkt); err != nil {
		return false
	}
	return true
}

// All returns all currently registered sessions in deterministic registration order.
func (m *Manager) All() []*Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Session, 0, len(m.order))
	for _, serial := range m.order {
		if s, ok := m.sessions[serial]; ok {
			out = append(out, s)
		}
	}
	return out
}

// SetInboundIPHandler installs a shared L3 packet sink on all current and future
// sessions registered with this Manager.
func (m *Manager) SetInboundIPHandler(fn func(serial string, pkt []byte)) {
	m.mu.Lock()
	m.inboundIPFn = fn
	sessions := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()

	for _, s := range sessions {
		sessSerial := s.Serial()
		if fn == nil {
			s.SetInboundIPHandler(nil)
		} else {
			s.SetInboundIPHandler(func(pkt []byte) {
				fn(sessSerial, pkt)
			})
		}
	}
}

// SetOnChange registers a callback invoked when sessions register, unregister, or fail over.
func (m *Manager) SetOnChange(fn func()) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}
