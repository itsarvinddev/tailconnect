package signaling

import (
	"encoding/base64"
	"io"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const maxClipboardJSONBytes = (clipboard.MaxPlatformBytes+2)/3*4 + 4096

// Clipboard images need more space than the generic 1 MiB JSON reader permits.
// Read one bounded document, rejecting oversized or trailing input explicitly.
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
	if len(value) > (clipboard.MaxPlatformBytes+2)/3*4 {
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
