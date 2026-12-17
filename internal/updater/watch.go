package updater

import (
	"context"
	"time"
)

// Default timing for Watch: the first check waits until startup has settled,
// then the manifest is read a few times a day.
const (
	DefaultWatchDelay    = 2 * time.Minute
	DefaultWatchInterval = 6 * time.Hour
)

// Watch checks for updates in the background until ctx ends. It calls
// onAvailable once for each newer version it finds, so a version that is still
// available on later checks does not repeat the notice. Failed checks are
// retried on the next interval. Watch returns at once when checks are
// disabled.
func (c *Checker) Watch(ctx context.Context, delay, interval time.Duration, onAvailable func(CheckResult)) {
	if c == nil || c.disabled || onAvailable == nil {
		return
	}
	if delay < 0 {
		delay = 0
	}
	if interval <= 0 {
		interval = DefaultWatchInterval
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	announced := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		res := c.Check(ctx, false)
		if res.UpdateAvailable && res.Error == "" && res.LatestVersion != "" && res.LatestVersion != announced {
			announced = res.LatestVersion
			onAvailable(res)
		}
		timer.Reset(interval)
	}
}
