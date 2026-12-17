package updater

import (
	"context"
	"time"
)

const (
	DefaultWatchDelay    = 2 * time.Minute
	DefaultWatchInterval = 6 * time.Hour
)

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
