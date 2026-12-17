package signaling

import (
	"encoding/base64"
	"io"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	maxClipboardBase64Bytes = (clipboard.MaxPlatformBytes + 2) / 3 * 4
	maxClipboardJSONBytes   = maxClipboardBase64Bytes + 4096
)

func decodeClipboardJSON(body io.Reader, target any) error {
	raw, err := io.ReadAll(io.LimitReader(body, maxClipboardJSONBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxClipboardJSONBytes {
		return clipboard.ErrPayloadTooLarge
	}
	return protocol.DecodeJSON(raw, target)
}

func decodeClipboardContent(value string) ([]byte, error) {
	if len(value) > maxClipboardBase64Bytes {
		return nil, clipboard.ErrPayloadTooLarge
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, err
	}
	if len(data) > clipboard.MaxPlatformBytes {
		return nil, clipboard.ErrPayloadTooLarge
	}
	return data, nil
}
