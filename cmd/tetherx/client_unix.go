//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/user"
	"slices"
	"strconv"
	"syscall"
)

// socketGroupHint explains how to get access to a socket owned by another group.
func socketGroupHint(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	gid := strconv.FormatUint(uint64(st.Gid), 10)
	name := gid
	if g, err := user.LookupGroupId(gid); err == nil {
		name = g.Name
	}
	if u, err := user.Current(); err == nil {
		if ids, err := u.GroupIds(); err == nil && slices.Contains(ids, gid) {
			return fmt.Sprintf("you are in group %q but this login session predates it; log out and back in, or run: newgrp %s", name, name)
		}
	}
	return fmt.Sprintf("socket belongs to group %q; run: sudo usermod -aG %s \"$USER\", then log out and back in", name, name)
}
