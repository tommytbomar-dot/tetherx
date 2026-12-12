package dns

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	mdns "github.com/miekg/dns"
)

// Cache persistence: the answer cache (fresh and stale-eligible entries, with
// absolute expiry times) is written to the state dir every persistInterval and on
// Close, and loaded at start so a daemon restart is not a cold cache.
//
// File format (little endian), version 1:
//
//	"TXDC" | u8 version | u32 count | records... | u32 CRC-32 (IEEE) of all prior bytes
//	record: u8 flags(1=DO,2=CD) | u16 qtype | u16 qclass | i64 expiresAt(unix ns) |
//	        i64 storedAt(unix ns) | u32 origTTL | u16 wireLen | wire (packed answer)
//
// Records are most-recently-used first. Any corruption (bad magic, version, CRC,
// framing, or unparsable message) discards the whole file.
const (
	persistMagic    = "TXDC"
	persistVersion  = 1
	persistInterval = 5 * time.Minute
	// persistMaxBytes bounds the file; least-recently-used entries past it are dropped.
	persistMaxBytes = 8 << 20
	// CacheFileName is the cache file inside the daemon's state dir.
	CacheFileName = "dns_cache.bin"
)

var errCacheFileCorrupt = errors.New("dns: cache file corrupt")

type persistedEntry struct {
	key       cacheKey
	msg       *mdns.Msg
	storedAt  time.Time
	expiresAt time.Time
	origTTL   uint32
}

// EnablePersistence loads the cache from dir/dns_cache.bin and keeps it saved there
// (every 5 min when changed, and on Close). It is a no-op when the config disabled
// persistence or dir is empty. A missing or corrupt file just means a cold cache.
func (s *Server) EnablePersistence(dir string) (loaded int, err error) {
	if !s.persistOn || dir == "" {
		return 0, nil
	}
	path := filepath.Join(dir, CacheFileName)
	loaded, err = s.cache.load(path, wallNow())
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	s.persistPath.Store(&path)
	s.savedGen.Store(s.cache.gen.Load())
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		t := time.NewTicker(persistInterval)
		defer t.Stop()
		for {
			select {
			case <-s.bgCtx.Done():
				return
			case <-t.C:
				_ = s.saveCache()
			}
		}
	}()
	return loaded, err
}

// saveCache writes the cache if it changed since the last save.
func (s *Server) saveCache() error {
	p := s.persistPath.Load()
	if p == nil {
		return nil
	}
	gen := s.cache.gen.Load()
	if gen == s.savedGen.Load() {
		return nil
	}
	if err := s.cache.save(*p, wallNow()); err != nil {
		return err
	}
	s.savedGen.Store(gen)
	return nil
}

func (c *dnsCache) snapshotEntries(now time.Time) []persistedEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]persistedEntry, 0, c.ll.Len())
	for e := c.ll.Front(); e != nil; e = e.Next() {
		ent := e.Value.(*cacheEntry)
		if !now.Before(ent.expiresAt) && (c.staleMaxAge <= 0 || now.Sub(ent.expiresAt) > c.staleMaxAge) {
			continue
		}
		// Stored messages are never mutated after put, so they may be read (copied)
		// outside the lock; Pack (which mutates OPT) only ever sees the copy.
		out = append(out, persistedEntry{key: ent.key, msg: ent.msg, storedAt: ent.storedAt, expiresAt: ent.expiresAt, origTTL: ent.origTTL})
	}
	return out
}

func (c *dnsCache) save(path string, now time.Time) error {
	entries := c.snapshotEntries(now)
	var buf bytes.Buffer
	buf.WriteString(persistMagic)
	buf.WriteByte(persistVersion)
	countAt := buf.Len()
	buf.Write(make([]byte, 4))
	var count uint32
	var hdr [29]byte
	for _, ent := range entries {
		m := ent.msg.Copy()
		m.Compress = true
		wire, err := m.Pack()
		if err != nil || len(wire) > 0xFFFF {
			continue
		}
		if buf.Len()+len(hdr)+len(wire)+4 > persistMaxBytes {
			break
		}
		var flags byte
		if ent.key.do {
			flags |= 1
		}
		if ent.key.cd {
			flags |= 2
		}
		hdr[0] = flags
		binary.LittleEndian.PutUint16(hdr[1:], ent.key.qtype)
		binary.LittleEndian.PutUint16(hdr[3:], ent.key.qclass)
		binary.LittleEndian.PutUint64(hdr[5:], uint64(ent.expiresAt.UnixNano()))
		binary.LittleEndian.PutUint64(hdr[13:], uint64(ent.storedAt.UnixNano()))
		binary.LittleEndian.PutUint32(hdr[21:], ent.origTTL)
		binary.LittleEndian.PutUint16(hdr[25:], uint16(len(wire)))
		buf.Write(hdr[:27])
		buf.Write(wire)
		count++
	}
	b := buf.Bytes()
	binary.LittleEndian.PutUint32(b[countAt:], count)
	b = binary.LittleEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
	return writeFileAtomic(path, b, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".dns_cache-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op after a successful rename
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// load restores entries from path, dropping ones past the stale window (or with
// implausible times). It returns how many were restored.
func (c *dnsCache) load(path string, now time.Time) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, persistMaxBytes+1))
	if err != nil {
		return 0, err
	}
	entries, err := decodeCacheFile(data)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", err, path)
	}
	maxFuture := now.Add(maxCacheTTLSeconds*time.Second + time.Minute)
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, ent := range entries { // MRU first: append at the back to keep LRU order
		if c.ll.Len() >= c.capacity {
			break
		}
		if ent.expiresAt.After(maxFuture) {
			continue
		}
		if !now.Before(ent.expiresAt) && (c.staleMaxAge <= 0 || now.Sub(ent.expiresAt) > c.staleMaxAge) {
			continue
		}
		if _, exists := c.items[ent.key]; exists {
			continue
		}
		e := &cacheEntry{key: ent.key, msg: ent.msg, storedAt: ent.storedAt, expiresAt: ent.expiresAt, origTTL: ent.origTTL}
		c.items[ent.key] = c.ll.PushBack(e)
		n++
	}
	return n, nil
}

func decodeCacheFile(data []byte) ([]persistedEntry, error) {
	if len(data) < len(persistMagic)+1+4+4 || len(data) > persistMaxBytes || string(data[:4]) != persistMagic {
		return nil, errCacheFileCorrupt
	}
	if data[4] != persistVersion {
		return nil, fmt.Errorf("dns: unsupported cache file version %d", data[4])
	}
	body, sum := data[:len(data)-4], binary.LittleEndian.Uint32(data[len(data)-4:])
	if crc32.ChecksumIEEE(body) != sum {
		return nil, errCacheFileCorrupt
	}
	count := binary.LittleEndian.Uint32(body[5:9])
	rest := body[9:]
	out := make([]persistedEntry, 0, min(int(count), 1<<16))
	for i := uint32(0); i < count; i++ {
		if len(rest) < 27 {
			return nil, errCacheFileCorrupt
		}
		flags := rest[0]
		qtype := binary.LittleEndian.Uint16(rest[1:])
		qclass := binary.LittleEndian.Uint16(rest[3:])
		expiresAt := time.Unix(0, int64(binary.LittleEndian.Uint64(rest[5:])))
		storedAt := time.Unix(0, int64(binary.LittleEndian.Uint64(rest[13:])))
		origTTL := binary.LittleEndian.Uint32(rest[21:])
		wl := int(binary.LittleEndian.Uint16(rest[25:]))
		rest = rest[27:]
		if len(rest) < wl {
			return nil, errCacheFileCorrupt
		}
		msg := new(mdns.Msg)
		if err := msg.Unpack(rest[:wl]); err != nil || len(msg.Question) != 1 {
			return nil, errCacheFileCorrupt
		}
		rest = rest[wl:]
		q := msg.Question[0]
		if q.Qtype != qtype || q.Qclass != qclass {
			return nil, errCacheFileCorrupt
		}
		out = append(out, persistedEntry{
			key:       cacheKey{name: lowerFqdn(q.Name), qtype: qtype, qclass: qclass, do: flags&1 != 0, cd: flags&2 != 0},
			msg:       msg,
			storedAt:  storedAt,
			expiresAt: expiresAt,
			origTTL:   origTTL,
		})
	}
	if len(rest) != 0 {
		return nil, errCacheFileCorrupt
	}
	return out, nil
}

func lowerFqdn(name string) string { return strings.ToLower(mdns.Fqdn(name)) }
