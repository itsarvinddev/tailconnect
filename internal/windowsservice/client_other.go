//go:build !windows

package windowsservice

import (
	"context"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type Client struct{}

func NewClient() *Client     { return &Client{} }
func (*Client) Active() bool { return false }
func (*Client) Status(context.Context) (Status, error) {
	return Status{Hint: "Windows remote unlock is available on Windows only"}, nil
}
func (*Client) Install(context.Context) error                     { return ErrUnavailable }
func (*Client) Uninstall(context.Context) error                   { return ErrUnavailable }
func (*Client) Grant(context.Context, string) error               { return ErrUnavailable }
func (*Client) SendSecureAttention(context.Context) error         { return ErrUnavailable }
func (*Client) Mode() string                                      { return "" }
func (*Client) Revoke(context.Context) error                      { return nil }
func (*Client) Inject(context.Context, protocol.InputEvent) error { return ErrUnavailable }
func (*Client) Capture(context.Context, int, int, ...int) (Frame, error) {
	return Frame{}, ErrUnavailable
}
