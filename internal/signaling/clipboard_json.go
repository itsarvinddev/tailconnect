package signaling

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"

	"github.com/itsarvinddev/tailassist/internal/clipboard"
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
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("clipboard request must contain one JSON value")
	}
	return nil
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
