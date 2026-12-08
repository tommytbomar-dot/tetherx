// Package wireless implements TetherX's TLS 1.3 SPKI-pinned wireless transport
// over Wi-Fi Direct or local Wi-Fi LAN, without requiring USB cables or ADB.
package wireless

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// DefaultPort is the default TCP/TLS listener port on the Android companion.
const DefaultPort = 17421

// PairingInfo holds parameters decoded from a `tetherx://pair?...` QR/URI string.
type PairingInfo struct {
	DeviceID    string
	Name        string
	Host        string
	Port        int
	Fingerprint string
	Token       string
	SSID        string
	PSK         string
}

// ParsePairingURI parses and validates a `tetherx://pair?...` URI.
func ParsePairingURI(raw string) (PairingInfo, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return PairingInfo{}, fmt.Errorf("wireless: parse pairing URI: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "tetherx") || !strings.EqualFold(u.Host, "pair") {
		return PairingInfo{}, fmt.Errorf("wireless: expected tetherx://pair URI, got %q", raw)
	}
	q := u.Query()
	id := strings.TrimSpace(q.Get("id"))
	host := strings.TrimSpace(q.Get("host"))
	fp := strings.TrimSpace(q.Get("fp"))
	token := strings.TrimSpace(q.Get("token"))
	if id == "" || host == "" || fp == "" || token == "" {
		return PairingInfo{}, errors.New("wireless: pairing URI missing required id, host, fp, or token")
	}
	port := DefaultPort
	if ps := strings.TrimSpace(q.Get("port")); ps != "" {
		p, err := strconv.Atoi(ps)
		if err != nil || p < 1 || p > 65535 {
			return PairingInfo{}, fmt.Errorf("wireless: invalid port %q", ps)
		}
		port = p
	}
	return PairingInfo{
		DeviceID:    id,
		Name:        strings.TrimSpace(q.Get("name")),
		Host:        host,
		Port:        port,
		Fingerprint: fp,
		Token:       token,
		SSID:        strings.TrimSpace(q.Get("ssid")),
		PSK:         strings.TrimSpace(q.Get("psk")),
	}, nil
}

// FormatPairingURI encodes info as a canonical `tetherx://pair?...` URI.
func FormatPairingURI(info PairingInfo) string {
	port := info.Port
	if port <= 0 {
		port = DefaultPort
	}
	q := url.Values{}
	q.Set("id", strings.TrimSpace(info.DeviceID))
	q.Set("host", strings.TrimSpace(info.Host))
	q.Set("port", strconv.Itoa(port))
	q.Set("fp", strings.TrimSpace(info.Fingerprint))
	q.Set("token", strings.TrimSpace(info.Token))
	if s := strings.TrimSpace(info.Name); s != "" {
		q.Set("name", s)
	}
	if s := strings.TrimSpace(info.SSID); s != "" {
		q.Set("ssid", s)
	}
	if s := strings.TrimSpace(info.PSK); s != "" {
		q.Set("psk", s)
	}
	u := url.URL{
		Scheme:   "tetherx",
		Host:     "pair",
		RawQuery: q.Encode(),
	}
	return u.String()
}
