package releasesign

import (
	"fmt"
	"strings"
	"testing"

	openpgp "github.com/ProtonMail/go-crypto/openpgp/v2"
)

func TestEmbeddedReleasePublicKey(t *testing.T) {
	keys, err := openpgp.ReadArmoredKeyRing(strings.NewReader(PublicKey))
	if err != nil || len(keys) != 1 || keys[0].PrivateKey != nil || fmt.Sprintf("%X", keys[0].PrimaryKey.Fingerprint) != Fingerprint {
		t.Fatal("unexpected embedded release key")
	}
	if len(keys[0].Subkeys) == 0 {
		t.Fatal("signing subkey missing")
	}
	for _, subkey := range keys[0].Subkeys {
		if subkey.PrivateKey != nil {
			t.Fatal("only public keys belong here")
		}
	}
}
