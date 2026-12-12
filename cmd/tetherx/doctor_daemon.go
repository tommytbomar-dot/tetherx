package main

import (
	"net/http"
	"os"
	"time"
)

// doctorProbeSystemDaemon reports a running system-service daemon when the
// per-user socket is absent (doctor run as a desktop user while the daemon runs
// as the tetherx system service): its socket exists, or its web API answers.
func doctorProbeSystemDaemon() (string, bool) {
	const sysSock = "/run/tetherx/tetherx.sock"
	c := http.Client{Timeout: 400 * time.Millisecond}
	if resp, err := c.Get("http://127.0.0.1:17420/api/status"); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return "system daemon active (web API http://127.0.0.1:17420)", true
		}
	}
	if _, err := os.Stat(sysSock); err == nil {
		return "system daemon socket present at " + sysSock, true
	}
	return "", false
}
