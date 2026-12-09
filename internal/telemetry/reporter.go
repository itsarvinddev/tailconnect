package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// NoopReporter discards all telemetry events cleanly.
type NoopReporter struct{}

func (NoopReporter) Name() string                        { return "noop" }
func (NoopReporter) Endpoint() string                    { return "" }
func (NoopReporter) Report(context.Context, Event) error { return nil }
func (NoopReporter) Close() error                        { return nil }

// WorkerReporter posts validated anonymous events to the self-hosted
// Cloudflare Worker + D1 collector (POST /v1/event).
type WorkerReporter struct {
	endpoint   string
	userAgent  string
	httpClient *http.Client
}

// WorkerReporterConfig configures WorkerReporter.
type WorkerReporterConfig struct {
	Endpoint   string
	AppVersion string
	HTTPClient *http.Client
}

// NewWorkerReporter constructs a primary Cloudflare Worker telemetry reporter.
func NewWorkerReporter(cfg WorkerReporterConfig) *WorkerReporter {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		endpoint = DefaultWorkerEndpoint
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: DefaultTimeout}
	}
	return &WorkerReporter{
		endpoint:   endpoint,
		userAgent:  "tailassist/" + SanitizeVersion(cfg.AppVersion),
		httpClient: client,
	}
}

func (r *WorkerReporter) Name() string     { return "worker" }
func (r *WorkerReporter) Endpoint() string { return r.endpoint }
func (r *WorkerReporter) Close() error     { return nil }

// Report validates ev and submits it as compact JSON to POST /v1/event.
func (r *WorkerReporter) Report(ctx context.Context, ev Event) error {
	if err := ev.Validate(); err != nil {
		return fmt.Errorf("invalid telemetry event: %w", err)
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal telemetry event: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build telemetry request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", r.userAgent)

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telemetry collector returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// PostHogReporter is an optional anonymous PostHog adapter that posts directly
// to PostHog's /capture/ endpoint with $process_person_profile=false and
// $geoip_disable=true so no person profiles or GeoIP lookups are ever created.
// For full IP suppression, also enable "Discard client IP data" in the PostHog
// project settings and keep any read key (phx_...) server-side behind the Worker.
type PostHogReporter struct {
	apiKey     string
	endpoint   string
	userAgent  string
	httpClient *http.Client
}

// PostHogReporterConfig configures PostHogReporter.
type PostHogReporterConfig struct {
	APIKey     string
	Host       string
	AppVersion string
	HTTPClient *http.Client
}

// NewPostHogReporter builds an anonymous-only PostHog reporter.
func NewPostHogReporter(cfg PostHogReporterConfig) (*PostHogReporter, error) {
	key := strings.TrimSpace(cfg.APIKey)
	if key == "" {
		return nil, errors.New("posthog api key is required")
	}
	host := strings.TrimRight(strings.TrimSpace(cfg.Host), "/")
	if host == "" {
		host = DefaultPostHogHost
	}
	endpoint := host + "/capture/"
	if strings.HasSuffix(host, "/capture") {
		endpoint = host + "/"
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: DefaultTimeout}
	}
	return &PostHogReporter{
		apiKey:     key,
		endpoint:   endpoint,
		userAgent:  "tailassist/" + SanitizeVersion(cfg.AppVersion),
		httpClient: client,
	}, nil
}

func (r *PostHogReporter) Name() string     { return "posthog" }
func (r *PostHogReporter) Endpoint() string { return r.endpoint }
func (r *PostHogReporter) Close() error     { return nil }

type postHogCapturePayload struct {
	APIKey     string         `json:"api_key"`
	Event      string         `json:"event"`
	DistinctID string         `json:"distinct_id"`
	Properties map[string]any `json:"properties"`
}

// Report sends an anonymous event to PostHog /capture/ with person profiles
// and GeoIP explicitly disabled.
func (r *PostHogReporter) Report(ctx context.Context, ev Event) error {
	if err := ev.Validate(); err != nil {
		return fmt.Errorf("invalid telemetry event: %w", err)
	}

	props := map[string]any{
		"$process_person_profile": false,
		"$geoip_disable":          true,
		"$lib":                    "tailassist",
		"$lib_version":            ev.AppVersion,
		"schema_version":          ev.SchemaVersion,
		"os":                      ev.OS,
		"arch":                    ev.Arch,
		"app_version":             ev.AppVersion,
		"day":                     ev.Day,
	}
	if ev.Type == EventSessionEnd {
		props["mode"] = ev.Mode
		props["connection"] = ev.Connection
		props["participants_bucket"] = ev.ParticipantsBucket
		props["duration_bucket"] = ev.DurationBucket
	}

	payload := postHogCapturePayload{
		APIKey:     r.apiKey,
		Event:      "tailassist_" + string(ev.Type),
		DistinctID: ev.InstallHash,
		Properties: props,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal posthog payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build posthog request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", r.userAgent)

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("posthog capture returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// MultiReporter fans out events to multiple reporters (e.g. Worker + PostHog hybrid mode).
type MultiReporter struct {
	reporters []Reporter
}

// NewMultiReporter creates a composite reporter ignoring nil entries.
func NewMultiReporter(reporters ...Reporter) *MultiReporter {
	out := make([]Reporter, 0, len(reporters))
	for _, rep := range reporters {
		if rep != nil {
			out = append(out, rep)
		}
	}
	return &MultiReporter{reporters: out}
}

func (m *MultiReporter) Name() string {
	if len(m.reporters) == 0 {
		return "noop"
	}
	names := make([]string, 0, len(m.reporters))
	for _, rep := range m.reporters {
		names = append(names, rep.Name())
	}
	return strings.Join(names, "+")
}

func (m *MultiReporter) Endpoint() string {
	endpoints := make([]string, 0, len(m.reporters))
	for _, rep := range m.reporters {
		if ep := rep.Endpoint(); ep != "" {
			endpoints = append(endpoints, ep)
		}
	}
	return strings.Join(endpoints, ", ")
}

func (m *MultiReporter) Report(ctx context.Context, ev Event) error {
	var errs []error
	for _, rep := range m.reporters {
		if err := rep.Report(ctx, ev); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rep.Name(), err))
		}
	}
	return errors.Join(errs...)
}

func (m *MultiReporter) Close() error {
	var errs []error
	for _, rep := range m.reporters {
		if err := rep.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
