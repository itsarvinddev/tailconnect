// Package releasesign verifies detached signatures from the release publisher.
// The trust anchor ships with the application and is never fetched from the feed.
package releasesign

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"

	openpgp "github.com/ProtonMail/go-crypto/openpgp/v2"
)

//go:embed tailconnect-release.asc
var PublicKey string

// Fingerprint selects the corresponding primary key in the signer’s local keyring.
const Fingerprint = "5A3074A4E88012C148CE9AC4360819D79500ADBC"

// Verify requires a binary signature over the exact bytes downloaded.
func Verify(key string, data, signature []byte) error {
	keys, err := openpgp.ReadArmoredKeyRing(bytes.NewBufferString(key))
	if err != nil || len(keys) != 1 || keys[0].PrivateKey != nil {
		return errors.New("invalid release public key")
	}
	sig, _, err := openpgp.VerifyArmoredDetachedSignature(keys, bytes.NewReader(data), bytes.NewReader(signature), nil)
	if err != nil {
		return fmt.Errorf("invalid release signature: %w", err)
	}
	if sig.SigType != 0 {
		return errors.New("expected a binary release signature")
	}
	return nil
}
