//go:build !linux

package power

// No inhibitor or battery backend outside Linux; the Controller still detects
// resume through the wall-vs-monotonic clock jump.
func defaultInhibitor() Inhibitor       { return nil }
func defaultBattery() BatterySource     { return nil }
func defaultSleepWatcher() SleepWatcher { return nil }
