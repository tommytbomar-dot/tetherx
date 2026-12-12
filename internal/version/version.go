// Package version is the single source of truth for the TetherX release version
// and the build metadata (VCS revision, dirty flag, build time) shown by
// `tetherx version` and reported by the daemon in /api/status.
//
// Bump Version for each release. Release builds may also stamp it, and the build
// time, at link time:
//
//	go build -ldflags "-X github.com/tetherx/tetherx/internal/version.Version=1.2.1 \
//	  -X github.com/tetherx/tetherx/internal/version.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" ./cmd/tetherx
//
// The VCS revision and dirty flag come from runtime/debug.ReadBuildInfo, which Go
// fills in automatically when building inside a git checkout.
package version

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// Version is the TetherX release version (no leading "v").
var Version = "1.3.0-dev"

// BuildTime is an optional RFC 3339 build timestamp stamped with -ldflags -X.
var BuildTime = ""

// Info describes the running binary.
type Info struct {
	Version    string `json:"version"`
	Revision   string `json:"revision,omitempty"`
	Dirty      bool   `json:"dirty"`
	CommitTime string `json:"commit_time,omitempty"`
	BuildTime  string `json:"build_time,omitempty"`
	// BuildTimeSource is "ldflags" when BuildTime was stamped at link time, or
	// "file" when it is the executable's modification time (a local go build).
	BuildTimeSource string `json:"build_time_source,omitempty"`
	GoVersion       string `json:"go_version"`
	Platform        string `json:"platform"`
}

var get = sync.OnceValue(func() Info {
	return collect(debug.ReadBuildInfo, executableModTime)
})

// Get returns the (cached) build information of the running binary.
func Get() Info { return get() }

// String is the one-line form printed by `tetherx version`.
func String() string { return Get().String() }

func collect(readBuildInfo func() (*debug.BuildInfo, bool), exeModTime func() (time.Time, bool)) Info {
	info := Info{
		Version:   strings.TrimPrefix(strings.TrimSpace(Version), "v"),
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}
	if info.Version == "" {
		info.Version = "0.0.0-dev"
	}
	if bi, ok := readBuildInfo(); ok && bi != nil {
		if bi.GoVersion != "" {
			info.GoVersion = bi.GoVersion
		}
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				info.Revision = s.Value
			case "vcs.modified":
				info.Dirty = s.Value == "true"
			case "vcs.time":
				info.CommitTime = s.Value
			}
		}
	}
	if bt := strings.TrimSpace(BuildTime); bt != "" {
		info.BuildTime, info.BuildTimeSource = bt, "ldflags"
	} else if t, ok := exeModTime(); ok {
		info.BuildTime, info.BuildTimeSource = t.UTC().Format(time.RFC3339), "file"
	}
	return info
}

func executableModTime() (time.Time, bool) {
	exe, err := os.Executable()
	if err != nil {
		return time.Time{}, false
	}
	st, err := os.Stat(exe)
	if err != nil {
		return time.Time{}, false
	}
	return st.ModTime(), true
}

// ShortRevision returns the first 12 characters of the VCS revision.
func (i Info) ShortRevision() string {
	if len(i.Revision) > 12 {
		return i.Revision[:12]
	}
	return i.Revision
}

// String renders e.g.
// "tetherx 1.2.0 (rev 1a2b3c4d5e6f, dirty, built 2026-12-11T21:22:00Z, go1.27.4 linux/amd64)".
func (i Info) String() string {
	var parts []string
	if rev := i.ShortRevision(); rev != "" {
		parts = append(parts, "rev "+rev)
		if i.Dirty {
			parts = append(parts, "dirty")
		}
	} else {
		parts = append(parts, "rev unknown")
	}
	switch {
	case i.BuildTime != "" && i.BuildTimeSource == "file":
		parts = append(parts, "built "+i.BuildTime+" (file time)")
	case i.BuildTime != "":
		parts = append(parts, "built "+i.BuildTime)
	}
	parts = append(parts, i.GoVersion+" "+i.Platform)
	return fmt.Sprintf("tetherx %s (%s)", i.Version, strings.Join(parts, ", "))
}
