package tailnet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultTailscaleAPIBaseURL is the Tailscale REST API v2 base URL.
const DefaultTailscaleAPIBaseURL = "https://api.tailscale.com"

// HTTPDeviceInviteClient implements DeviceInviteClient against Tailscale REST API v2
// (POST/GET /api/v2/device/{deviceId}/device-invites and DELETE /api/v2/device-invites/{id}).
type HTTPDeviceInviteClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewHTTPDeviceInviteClient constructs a scoped Tailscale REST API v2 client.
func NewHTTPDeviceInviteClient(apiKey, baseURL string, httpClient *http.Client) (*HTTPDeviceInviteClient, error) {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, errors.New("tailscale API key is required for device-invites")
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DefaultTailscaleAPIBaseURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &HTTPDeviceInviteClient{
		baseURL:    base,
		apiKey:     key,
		httpClient: httpClient,
	}, nil
}

type apiDeviceInviteCreatePayload struct {
	MultiUse      bool   `json:"multiUse"`
	AllowExitNode bool   `json:"allowExitNode"`
	Email         string `json:"email,omitempty"`
}

type apiDeviceInviteResponse struct {
	ID        string    `json:"id"`
	InviteURL string    `json:"inviteUrl"`
	Created   time.Time `json:"created"`
	Accepted  bool      `json:"accepted"`
}

// CreateInvite creates a single-use or multi-use cross-tailnet share invite for a device.
func (c *HTTPDeviceInviteClient) CreateInvite(ctx context.Context, req DeviceInviteRequest) (DeviceInviteResponse, error) {
	if strings.TrimSpace(req.DeviceID) == "" {
		return DeviceInviteResponse{}, errors.New("device_id is required")
	}

	payload := []apiDeviceInviteCreatePayload{{
		MultiUse:      req.MultiUse,
		AllowExitNode: req.AllowExitNode,
		Email:         strings.TrimSpace(req.Email),
	}}
	body, err := json.Marshal(payload)
	if err != nil {
		return DeviceInviteResponse{}, err
	}

	endpoint := fmt.Sprintf("%s/api/v2/device/%s/device-invites", c.baseURL, url.PathEscape(req.DeviceID))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return DeviceInviteResponse{}, err
	}
	c.setHeaders(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return DeviceInviteResponse{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return DeviceInviteResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return DeviceInviteResponse{}, fmt.Errorf("tailscale create device-invite HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var list []apiDeviceInviteResponse
	if err := json.Unmarshal(raw, &list); err == nil && len(list) > 0 {
		return mapAPIInvite(list[0]), nil
	}
	var single apiDeviceInviteResponse
	if err := json.Unmarshal(raw, &single); err != nil {
		return DeviceInviteResponse{}, fmt.Errorf("decode device-invite response: %w", err)
	}
	return mapAPIInvite(single), nil
}

// ListInvites retrieves active cross-tailnet invites for deviceID.
func (c *HTTPDeviceInviteClient) ListInvites(ctx context.Context, deviceID string) ([]DeviceInviteResponse, error) {
	if strings.TrimSpace(deviceID) == "" {
		return nil, errors.New("device_id is required")
	}

	endpoint := fmt.Sprintf("%s/api/v2/device/%s/device-invites", c.baseURL, url.PathEscape(deviceID))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("tailscale list device-invites HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var list []apiDeviceInviteResponse
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("decode device-invites list: %w", err)
	}
	out := make([]DeviceInviteResponse, 0, len(list))
	for _, item := range list {
		out = append(out, mapAPIInvite(item))
	}
	return out, nil
}

// DeleteInvite revokes a previously generated device invite.
func (c *HTTPDeviceInviteClient) DeleteInvite(ctx context.Context, inviteID string) error {
	if strings.TrimSpace(inviteID) == "" {
		return errors.New("invite_id is required")
	}

	endpoint := fmt.Sprintf("%s/api/v2/device-invites/%s", c.baseURL, url.PathEscape(inviteID))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	c.setHeaders(httpReq)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("tailscale delete device-invite HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *HTTPDeviceInviteClient) setHeaders(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
}

func mapAPIInvite(in apiDeviceInviteResponse) DeviceInviteResponse {
	return DeviceInviteResponse{
		ID:        in.ID,
		InviteURL: in.InviteURL,
		CreatedAt: in.Created,
		Accepted:  in.Accepted,
	}
}
