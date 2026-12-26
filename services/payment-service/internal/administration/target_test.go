package administration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/postgres"
)

func TestReadTarget_ValidatesProtectedEnrollment(t *testing.T) {
	// given
	content := localDevTargetJSON(t)
	for _, test := range []struct {
		name, context, content, diagnostic string
		mode                               os.FileMode
	}{
		{"approved target", "kind-local-dev-insurance-hub", content, "", 0o600},
		{"wrong context", "other-context", content, "does not match enrollment", 0o600},
		{
			"wrong cluster", "kind-local-dev-insurance-hub",
			strings.ReplaceAll(content, "local-dev-postgres-payment", "local-dev-postgres-pricing"),
			"coordinates differ from environment policy", 0o600,
		},
		{
			"unknown field", "kind-local-dev-insurance-hub",
			strings.Replace(content, "{", `{"seedAllowed":true,`, 1),
			"invalid target enrollment", 0o600,
		},
		{
			"service-specific namespace", "kind-local-dev-insurance-hub",
			strings.ReplaceAll(content, "local-dev-all", "payment-specific-namespace"),
			"coordinates differ from environment policy", 0o600,
		},
		{
			"split service-specific namespace", "kind-local-dev-insurance-hub",
			strings.Replace(content, `"dataNamespace":"local-dev-all"`,
				`"dataNamespace":"payment-specific-namespace"`, 1),
			"coordinates differ from environment policy", 0o600,
		},
		{"Secret volume enrollment", "kind-local-dev-insurance-hub", content, "", 0o644},
		{"writable enrollment", "kind-local-dev-insurance-hub", content, "protected regular file", 0o664},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			path := secretVolumeFile(t, "target.json", test.content, test.mode)

			// when
			got, err := ReadTarget(path, "local-dev", test.context)

			// then
			if test.diagnostic == "" {
				if err != nil ||
					got.Host != "local-dev-postgres-payment-rw."+got.DataNamespace+
						".svc.cluster.local" {
					t.Fatalf(
						"expected approved enrollment, got %+v (%v)",
						got,
						err,
					)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.diagnostic) {
				t.Fatalf("expected refusal %q, got %v", test.diagnostic, err)
			}
		})
	}
}

func TestMigrationConnection_RequiresVerifiedMigratorURL(t *testing.T) {
	// given
	path := writeTestFile(t, "target.json", localDevTargetJSON(t), 0o600)
	target, err := ReadTarget(path, "local-dev", "kind-local-dev-insurance-hub")
	if err != nil {
		t.Fatal(err)
	}
	ca := writeTestFile(t, "ca.crt", "certificate", 0o600)
	base := "postgresql://go_payment_migrator:secret@" + target.Host + ":5432/payment" +
		"?sslmode=verify-full&sslrootcert=" + ca
	for _, test := range []struct{ name, url, diagnostic string }{
		{"direct connection", base, ""},
		{"writer credential", strings.Replace(base, "go_payment_migrator", postgres.WriterRole, 1), "does not match"},
		{"relaxed TLS", strings.Replace(base, "verify-full", "require", 1), "TLS verify-full"},
		{"loopback tunnel", base + "&hostaddr=127.0.0.1&port=15432", "TLS verify-full"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			credential := writeTestFile(t, "database-url", test.url, 0o600)

			// when
			got, gotCA, err := target.MigrationConnection(credential, ca)

			// then
			if test.diagnostic == "" {
				if err != nil || got != test.url || string(gotCA) != "certificate" {
					t.Fatalf("expected accepted connection, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.diagnostic) ||
				strings.Contains(err.Error(), "secret") {
				t.Fatalf(
					"expected redacted refusal %q, got %v",
					test.diagnostic,
					err,
				)
			}
		})
	}
}

func localDevTargetJSON(t *testing.T) string {
	t.Helper()
	disposable := false
	content, err := json.Marshal(Target{
		Environment:      "local-dev",
		Context:          "kind-local-dev-insurance-hub",
		DataNamespace:    "local-dev-all",
		ServiceNamespace: "local-dev-all",
		Cluster:          "local-dev-postgres-payment",
		ClusterUID:       "11111111-1111-4111-8111-111111111111",
		InstanceID:       "22222222-2222-4222-8222-222222222222",
		Database:         "payment",
		Host:             "local-dev-postgres-payment-rw.local-dev-all.svc.cluster.local",
		Disposable:       &disposable,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func writeTestFile(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// secretVolumeFile links a key to its file the way a Kubernetes Secret volume projects it.
func secretVolumeFile(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	data := writeTestFile(t, name, content, mode)
	path := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(data, path); err != nil {
		t.Fatal(err)
	}
	return path
}
