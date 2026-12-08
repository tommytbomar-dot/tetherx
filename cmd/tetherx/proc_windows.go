//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
)

func startDetachedProcess(bin string, args ...string) error {
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devNull.Close()

	cmd := exec.Command(bin, args...)
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = devNull
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func launchStandaloneBrowser(targetURL string) error {
	for _, candidate := range []string{
		"msedge.exe",
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		"chrome.exe",
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
	} {
		if path, err := exec.LookPath(candidate); err == nil {
			return startDetachedProcess(path, "--app="+targetURL)
		}
		if _, err := os.Stat(candidate); err == nil {
			return startDetachedProcess(candidate, "--app="+targetURL)
		}
	}
	if path, err := exec.LookPath("rundll32"); err == nil {
		return startDetachedProcess(path, "url.dll,FileProtocolHandler", targetURL)
	}
	return fmt.Errorf("no supported browser found; open %s manually", targetURL)
}
