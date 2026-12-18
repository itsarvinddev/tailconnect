package telemetry

import (
	"context"
	"errors"
	"slices"
)

var errCrashThrottled = errors.New("crash report throttled")

func (c *Client) buildCrashEvent(report CrashReport) (Event, error) {
	frames := SanitizeFrames(report.Frames)
	errorClass := SanitizeErrorClass(report.ErrorClass)
	c.mu.Lock()
	now := c.now().UTC()
	seed := c.state.Seed
	c.mu.Unlock()

	ev := Event{
		SchemaVersion: SchemaVersion,
		Type:          EventCrash,
		InstallHash:   DeriveMonthlyHash(seed, now),
		OS:            c.osName,
		Arch:          c.archName,
		AppVersion:    c.appVersion,
		Day:           now.Format("2006-01-02"),
		Component:     report.Component,
		Kind:          report.Kind,
		ErrorClass:    errorClass,
		Frames:        frames,
		Fingerprint:   CrashFingerprint(report.Component, report.Kind, errorClass, frames),
	}
	return ev, ev.Validate()
}

func (c *Client) reserveCrash(ev Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errCrashThrottled
	}
	if c.state.CrashDay != ev.Day {
		c.state.CrashDay = ev.Day
		c.state.CrashCount = 0
		c.state.CrashSent = nil
	}
	if c.state.CrashCount >= MaxCrashEventsPerDay || slices.Contains(c.state.CrashSent, ev.Fingerprint) {
		return errCrashThrottled
	}
	c.state.CrashCount++
	c.state.CrashSent = append(c.state.CrashSent, ev.Fingerprint)
	if err := c.store.save(c.state); err != nil && c.logger != nil {
		c.logger.Debug("telemetry crash throttle state not saved", "error", err)
	}
	return nil
}

func (c *Client) releaseCrash(ev Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.CrashDay != ev.Day {
		return
	}
	if i := slices.Index(c.state.CrashSent, ev.Fingerprint); i >= 0 {
		c.state.CrashSent = slices.Delete(c.state.CrashSent, i, i+1)
		if c.state.CrashCount > 0 {
			c.state.CrashCount--
		}
		_ = c.store.save(c.state)
	}
}

func (c *Client) prepareCrash(report CrashReport) (Event, bool, error) {
	if !c.Enabled() {
		return Event{}, false, nil
	}
	ev, err := c.buildCrashEvent(report)
	if err != nil {
		return Event{}, false, err
	}
	if err := c.reserveCrash(ev); err != nil {
		return Event{}, false, nil
	}
	return ev, true, nil
}

func (c *Client) deliverCrash(ctx context.Context, ev Event) error {
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := c.reporter.Report(reqCtx, ev); err != nil {
		c.releaseCrash(ev)
		return err
	}
	return nil
}

func (c *Client) SendCrash(ctx context.Context, report CrashReport) (bool, error) {
	ev, ok, err := c.prepareCrash(report)
	if !ok || err != nil {
		return false, err
	}
	if err := c.deliverCrash(ctx, ev); err != nil {
		return false, err
	}
	return true, nil
}

func (c *Client) RecordCrash(report CrashReport) bool {
	ev, ok, err := c.prepareCrash(report)
	if err != nil && c.logger != nil {
		c.logger.Debug("telemetry crash skipped", "error", err)
	}
	if !ok {
		return false
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		c.releaseCrash(ev)
		return false
	}
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		if err := c.deliverCrash(c.baseCtx, ev); err != nil && c.logger != nil {
			c.logger.Debug("telemetry crash not delivered", "error", err)
		}
	}()
	return true
}
