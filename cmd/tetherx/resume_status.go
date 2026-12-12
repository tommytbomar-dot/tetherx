package main

import "github.com/tetherx/tetherx/internal/session"

// resumeStatus is the "resume" object of /api/status.
func (d *daemonRuntime) resumeStatus() session.ResumeStatus {
	st := d.sessionResumeVault().Status()
	st.Enabled = d.getConfig().Network.SessionResume
	return st
}
