package config

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"sync"
)

const (
	minLeaseOctet = 10
	maxLeaseOctet = 250
	v6BaseHost    = 0x10
)

type leaseEntry struct {
	V4 string `json:"v4"`
	V6 string `json:"v6"`
}

type leaseDiskState struct {
	Leases map[string]leaseEntry `json:"leases"`
}

// LeaseStore persists deterministic virtual LAN IPv4/IPv6 leases keyed by device ID.
type LeaseStore struct {
	mu     sync.Mutex
	path   string
	leases map[string]leasePair
	usedV4 map[uint8]string
}

type leasePair struct {
	v4 netip.Addr
	v6 netip.Addr
}

// NewLeaseStore opens or initializes an atomic JSON-backed LeaseStore at path.
func NewLeaseStore(path string) (*LeaseStore, error) {
	if path == "" {
		return nil, errors.New("lease store path must not be empty")
	}
	s := &LeaseStore{
		path:   path,
		leases: make(map[string]leasePair),
		usedV4: make(map[uint8]string),
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read leases %q: %w", path, err)
	}
	if len(data) == 0 {
		return s, nil
	}
	var disk leaseDiskState
	if err := json.Unmarshal(data, &disk); err != nil {
		return nil, fmt.Errorf("decode leases %q: %w", path, err)
	}
	for id, entry := range disk.Leases {
		v4, err := netip.ParseAddr(entry.V4)
		if err != nil || !v4.Is4() {
			return nil, fmt.Errorf("invalid IPv4 lease for %q: %q", id, entry.V4)
		}
		v6, err := netip.ParseAddr(entry.V6)
		if err != nil || !v6.Is6() {
			return nil, fmt.Errorf("invalid IPv6 lease for %q: %q", id, entry.V6)
		}
		oct := v4.As4()[3]
		s.leases[id] = leasePair{v4: v4, v6: v6}
		s.usedV4[oct] = id
	}
	return s, nil
}

// Allocate returns the persisted IPv4 and IPv6 addresses for deviceID, assigning and
// saving a deterministic new pair from 10.214.0.10..250 and fd7e:7e40::10.. if unseen.
func (s *LeaseStore) Allocate(deviceID string) (netip.Addr, netip.Addr, error) {
	if deviceID == "" {
		return netip.Addr{}, netip.Addr{}, errors.New("device ID must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if existing, ok := s.leases[deviceID]; ok {
		return existing.v4, existing.v6, nil
	}

	for oct := minLeaseOctet; oct <= maxLeaseOctet; oct++ {
		if _, taken := s.usedV4[uint8(oct)]; taken {
			continue
		}
		idx := oct - minLeaseOctet
		v4 := netip.AddrFrom4([4]byte{10, 214, 0, uint8(oct)})
		v6Bytes := [16]byte{0xfd, 0x7e, 0x7e, 0x40}
		binary.BigEndian.PutUint16(v6Bytes[14:16], uint16(v6BaseHost+idx))
		v6 := netip.AddrFrom16(v6Bytes)

		s.leases[deviceID] = leasePair{v4: v4, v6: v6}
		s.usedV4[uint8(oct)] = deviceID
		if err := s.persistLocked(); err != nil {
			delete(s.leases, deviceID)
			delete(s.usedV4, uint8(oct))
			return netip.Addr{}, netip.Addr{}, err
		}
		return v4, v6, nil
	}

	return netip.Addr{}, netip.Addr{}, errors.New("virtual LAN lease pool exhausted")
}

// Lookup returns the leased addresses for deviceID without allocating a new lease.
func (s *LeaseStore) Lookup(deviceID string) (netip.Addr, netip.Addr, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.leases[deviceID]
	return p.v4, p.v6, ok
}

// ByIP resolves an allocated virtual LAN IPv4 or IPv6 address back to its deviceID.
func (s *LeaseStore) ByIP(ip netip.Addr) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.leases {
		if p.v4 == ip || p.v6 == ip {
			return id, true
		}
	}
	return "", false
}

func (s *LeaseStore) persistLocked() error {
	ids := make([]string, 0, len(s.leases))
	for id := range s.leases {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	disk := leaseDiskState{
		Leases: make(map[string]leaseEntry, len(s.leases)),
	}
	for _, id := range ids {
		p := s.leases[id]
		disk.Leases[id] = leaseEntry{
			V4: p.v4.String(),
			V6: p.v6.String(),
		}
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal leases: %w", err)
	}
	raw = append(raw, '\n')
	return writeFileAtomic(s.path, raw, 0o644)
}
