package stealth

import (
	"bytes"
	"net"
	"strings"
	"testing"
)

const testMobileUA = "Mozilla/5.0 (Linux; Android 15; Pixel 10 Pro XL) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Mobile Safari/537.36"

func TestCopyWithHTTPUserAgentMaskRewritesAndStripsHeaders(t *testing.T) {
	rawReq := strings.Join([]string{
		"GET /device/info HTTP/1.1",
		"Host: api.example.com",
		"User-Agent: Roku/DVP-12.5 (12.5.5.4174)",
		"X-Forwarded-For: 10.42.0.55",
		"Via: 1.1 tetherx",
		"Forwarded: for=10.42.0.55",
		"X-Real-IP: 10.42.0.55",
		"Proxy-Connection: keep-alive",
		"Accept: */*",
		"",
		"",
	}, "\r\n")

	var out bytes.Buffer
	n, err := CopyWithHTTPUserAgentMask(&out, strings.NewReader(rawReq), testMobileUA)
	if err != nil {
		t.Fatalf("CopyWithHTTPUserAgentMask: %v", err)
	}
	if n != int64(out.Len()) {
		t.Fatalf("returned byte count %d != written %d", n, out.Len())
	}

	got := out.String()
	if !strings.Contains(got, "User-Agent: "+testMobileUA+"\r\n") {
		t.Fatalf("expected rewritten User-Agent in output:\n%s", got)
	}
	for _, forbidden := range []string{"Roku/", "X-Forwarded-For", "Via:", "Forwarded:", "X-Real-IP", "Proxy-Connection"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("unexpected leaked header/token %q in output:\n%s", forbidden, got)
		}
	}
}

func TestCopyWithHTTPUserAgentMaskKeepAlivePostAndUpgrade(t *testing.T) {
	body := "payload=hello-world"
	keepAliveStream := strings.Join([]string{
		"POST /submit HTTP/1.1",
		"Host: example.com",
		"User-Agent: Debian APT-HTTP/1.3",
		"Content-Length: 19",
		"",
		body,
	}, "\r\n") + strings.Join([]string{
		"GET /ws HTTP/1.1",
		"Host: example.com",
		"User-Agent: Mozilla/5.0 (X11; Linux x86_64) Firefox/135.0",
		"Connection: Upgrade",
		"Upgrade: websocket",
		"",
		"RAW_WS_FRAME_BYTES\x00\xff\xfe",
	}, "\r\n")

	var out bytes.Buffer
	if _, err := CopyWithHTTPUserAgentMask(&out, strings.NewReader(keepAliveStream), testMobileUA); err != nil {
		t.Fatalf("keep-alive/upgrade failed: %v", err)
	}

	got := out.String()
	if strings.Contains(got, "APT-HTTP") || strings.Contains(got, "Linux x86_64") {
		t.Fatalf("expected both keep-alive requests to have UA masked:\n%s", got)
	}
	if strings.Count(got, "User-Agent: "+testMobileUA) != 2 {
		t.Fatalf("expected 2 rewritten User-Agents, got:\n%s", got)
	}
	if !strings.Contains(got, body) {
		t.Fatalf("POST body missing:\n%s", got)
	}
	if !strings.HasSuffix(got, "RAW_WS_FRAME_BYTES\x00\xff\xfe") {
		t.Fatalf("WebSocket tail bytes corrupted:\n%q", got)
	}
}

func TestCopyWithHTTPUserAgentMaskPassesNonHTTPAndTLSUnchanged(t *testing.T) {
	cases := []struct {
		name  string
		input []byte
	}{
		{
			name:  "TLS ClientHello",
			input: append([]byte{0x16, 0x03, 0x01, 0x00, 0x10}, bytes.Repeat([]byte{0xaa, 0x55}, 8)...),
		},
		{
			name:  "Near-match GETTO binary",
			input: []byte("GETTO_BINARY_PROTOCOL\x00\x01\x02\x03"),
		},
		{
			name:  "Short binary chunk under 8 bytes",
			input: []byte("GO"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			n, err := CopyWithHTTPUserAgentMask(&out, bytes.NewReader(tc.input), testMobileUA)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if n != int64(len(tc.input)) || !bytes.Equal(out.Bytes(), tc.input) {
				t.Fatalf("binary modified: got %x want %x", out.Bytes(), tc.input)
			}
		})
	}
}

func TestCopyWithHTTPUserAgentMaskDoesNotBlockOnShortNonHTTPStream(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, err := CopyWithHTTPUserAgentMask(&out, c1, testMobileUA)
		done <- err
	}()

	// Write a 1-byte TLS ClientHello start; reader must flush it immediately without waiting for 8 bytes.
	if _, err := c2.Write([]byte{0x16, 0x03}); err != nil {
		t.Fatal(err)
	}
	_ = c2.Close()
	if err := <-done; err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(out.Bytes(), []byte{0x16, 0x03}) {
		t.Fatalf("got %x want 1603", out.Bytes())
	}
}

func TestSanitizeHTTPClientHints(t *testing.T) {
	raw := "GET /check HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"User-Agent: Mozilla/5.0 (X11; Linux x86_64)\r\n" +
		"Sec-CH-UA-Platform: \"Linux\"\r\n" +
		"Sec-CH-UA-Mobile: ?0\r\n" +
		"Sec-CH-UA-Arch: \"x86\"\r\n" +
		"Sec-CH-UA-Bitness: \"64\"\r\n" +
		"Sec-CH-UA-Model: \"\"\r\n\r\n"

	var out bytes.Buffer
	if _, err := CopyWithHTTPUserAgentMask(&out, strings.NewReader(raw), testMobileUA); err != nil {
		t.Fatalf("CopyWithHTTPUserAgentMask: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, `Sec-Ch-Ua-Platform: "Android"`) {
		t.Fatalf("expected Sec-CH-UA-Platform rewritten to Android, got:\n%s", got)
	}
	if !strings.Contains(got, `Sec-Ch-Ua-Mobile: ?1`) {
		t.Fatalf("expected Sec-CH-UA-Mobile rewritten to ?1, got:\n%s", got)
	}
	for _, leak := range []string{"\"Linux\"", "?0", "Sec-Ch-Ua-Arch", "Sec-Ch-Ua-Bitness", "Sec-Ch-Ua-Model"} {
		if strings.Contains(got, leak) {
			t.Fatalf("leaked desktop hint %q in:\n%s", leak, got)
		}
	}
}
