package wireless

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Peer stores pinned TLS credentials and connection metadata for a paired Android device.
type Peer struct {
	DeviceID     string    `json:"device_id"`
	Name         string    `json:"name,omitempty"`
	Host         string    `json:"host"`
	Port         int       `json:"port"`
	Fingerprint  string    `json:"fingerprint"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret"`
	SSID         string    `json:"ssid,omitempty"`
	PSK          string    `json:"psk,omitempty"`
	PairedAt     time.Time `json:"paired_at"`
}

type peerDiskState struct {
	Peers map[string]Peer `json:"peers"`
}

// Store persists paired wireless peers atomically in JSON with 0600 permissions.
type Store struct {
	mu    sync.Mutex
	path  string
	peers map[string]Peer
}

// NewStore opens or initializes a Store at path.
func NewStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("wireless: store path must not be empty")
	}
	s := &Store{
		path:  path,
		peers: make(map[string]Peer),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("wireless: read store %q: %w", s.path, err)
	}
	var disk peerDiskState
	if err := json.Unmarshal(raw, &disk); err != nil {
		return fmt.Errorf("wireless: parse store %q: %w", s.path, err)
	}
	for k, p := range disk.Peers {
		s.peers[k] = p
	}
	return nil
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("wireless: create store dir: %w", err)
	}
	disk := peerDiskState{Peers: s.peers}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return fmt.Errorf("wireless: marshal store: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".wireless_peers-*.tmp")
	if err != nil {
		return fmt.Errorf("wireless: create temp store: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// List returns all paired peers sorted deterministically by DeviceID.
func (s *Store) List() []Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Peer, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Peer) int {
		return strings.Compare(a.DeviceID, b.DeviceID)
	})
	return out
}

// Get looks up a paired peer by deviceID.
func (s *Store) Get(deviceID string) (Peer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.peers[deviceID]
	return p, ok
}

// Upsert saves or updates peer and persists the store atomically.
func (s *Store) Upsert(peer Peer) error {
	if strings.TrimSpace(peer.DeviceID) == "" {
		return errors.New("wireless: peer device_id must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.peers[peer.DeviceID]
	s.peers[peer.DeviceID] = peer
	if err := s.saveLocked(); err != nil {
		if prev.DeviceID == "" {
			delete(s.peers, peer.DeviceID)
		} else {
			s.peers[peer.DeviceID] = prev
		}
		return err
	}
	return nil
}

// UpdateHost sets deviceID's stored host, but only while its record still has clientID,
// so a slow reachability scan never writes back credentials replaced by a re-pair
// or brings back a peer removed meanwhile. A stale call is a no-op.
func (s *Store) UpdateHost(deviceID, clientID, host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.peers[deviceID]
	if !ok || cur.ClientID != clientID || cur.Host == host {
		return nil
	}
	prev := cur
	cur.Host = host
	s.peers[deviceID] = cur
	if err := s.saveLocked(); err != nil {
		s.peers[deviceID] = prev
		return err
	}
	return nil
}

// Remove deletes deviceID from the store if present.
func (s *Store) Remove(deviceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.peers[deviceID]
	if !ok {
		return nil
	}
	delete(s.peers, deviceID)
	if err := s.saveLocked(); err != nil {
		s.peers[deviceID] = prev
		return err
	}
	return nil
}
