package postgres

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenMigrationDatabase_RejectsUntrustedInputs(t *testing.T) {
	// given
	databaseURL, ca := migrationConnectionFixture(t)
	for _, test := range []struct {
		name, url, host string
		ca              []byte
		want            error
	}{
		{"missing CA", databaseURL, "127.0.0.1", nil, errInvalidCA},
		{"different host", databaseURL, "different-host", ca, errInvalidConnection},
		{"writer login", replaceUser(t, databaseURL, WriterRole), "127.0.0.1", ca, errInvalidConnection},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			db, err := OpenMigrationDatabase(t.Context(), test.url, test.host, test.ca)

			// then
			if db != nil || !errors.Is(err, test.want) {
				t.Fatalf("expected %v, got %v", test.want, err)
			}
		})
	}
}

func migrationConnectionFixture(t *testing.T) (string, []byte) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1)}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"sslmode": {"verify-full"}, "sslrootcert": {path}}
	connection := &url.URL{
		Scheme: "postgresql", Host: "127.0.0.1:1", Path: "/payment",
		User:     url.UserPassword("go_payment_migrator", "synthetic"),
		RawQuery: query.Encode(),
	}
	return connection.String(), ca
}

func replaceUser(t *testing.T, databaseURL, user string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(user, "synthetic")
	return parsed.String()
}
