//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func launchStandaloneBrowser(targetURL string) error {
	if runtime.GOOS == "darwin" {
		if path, err := exec.LookPath("open"); err == nil {
			return startDetachedProcess(path, targetURL)
		}
		return fmt.Errorf("open command not found; open %s manually", targetURL)
	}
	for _, bin := range []string{"google-chrome", "chromium", "chromium-browser", "brave-browser", "microsoft-edge"} {
		if path, err := exec.LookPath(bin); err == nil {
			return startDetachedProcess(path, "--app="+targetURL, "--class=TetherX")
		}
	}
	if path, err := exec.LookPath("firefox"); err == nil {
		return startDetachedProcess(path, "--new-window", targetURL)
	}
	if path, err := exec.LookPath("xdg-open"); err == nil {
		return startDetachedProcess(path, targetURL)
	}
	return fmt.Errorf("no supported browser or xdg-open found; open %s manually", targetURL)
}
