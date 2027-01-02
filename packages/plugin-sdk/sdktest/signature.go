package sdktest

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// SignArtifact returns a detached signature and a matching temporary trust key.
func SignArtifact(t TestingT, content, address string) (sdk.ArtifactVerification, string) {
	t.Helper()
	key, err := openpgp.NewEntity("Test publisher", "", "test@example.invalid", nil)
	if err != nil {
		t.Fatalf("generate test key: %v", err)
	}
	var public, signature bytes.Buffer
	if err := key.Serialize(&public); err != nil {
		t.Fatalf("serialize test key: %v", err)
	}
	path := filepath.Join(t.TempDir(), "publisher.gpg")
	if err := os.WriteFile(path, public.Bytes(), 0o600); err != nil {
		t.Fatalf("write test key: %v", err)
	}
	if err := openpgp.DetachSign(&signature, key, strings.NewReader(content), nil); err != nil {
		t.Fatalf("sign fixture: %v", err)
	}
	return sdk.ArtifactVerification{Policy: "required", SignatureURL: address, PublicKeyPath: path, Fingerprint: fmt.Sprintf("%X", key.PrimaryKey.Fingerprint)}, signature.String()
}
