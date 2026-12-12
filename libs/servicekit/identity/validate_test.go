package identity_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/identity"
)

const (
	canonicalServiceName   = "go-service"
	canonicalVersionReason = "must use git- followed by 12 lowercase hexadecimal " +
		"characters with at least one nonzero character outside development"
	nonDevelopmentReason = "must use explicit non-development environment, version and " +
		"instance when enabled"
)

func canonicalIdentity() identity.Identity {
	return identity.Identity{
		ServiceNamespace: "insurance-hub",
		ServiceName:      canonicalServiceName,
		ServiceVersion:   "git-1a2b3c4d5e6f",
		ServiceInstance:  releaseInstance,
		Environment:      "qa",
		Implementation:   "go",
	}
}

func TestValidate_AcceptsCanonicalIdentity(t *testing.T) {
	// given
	cases := []struct {
		name    string
		change  func(*identity.Identity)
		enabled bool
	}{
		{"QA release with telemetry", func(*identity.Identity) {}, true},
		{"QA release without telemetry", func(*identity.Identity) {}, false},
		{"zero-padded revision", func(v *identity.Identity) {
			v.ServiceVersion = "git-000000000001"
		}, true},
		{"longest identity value", func(v *identity.Identity) {
			v.ServiceInstance = strings.Repeat("a", 128)
		}, true},
		{"development defaults without telemetry", func(v *identity.Identity) {
			*v = identity.DevelopmentIdentity(canonicalServiceName, 4321)
		}, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// given
			value := canonicalIdentity()
			test.change(&value)

			// when
			err := identity.Validate(value, canonicalServiceName, test.enabled)
			// then
			if err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestValidate_RejectsInvalidIdentitySafely(t *testing.T) {
	// given
	const privateMarker = "private-identity-marker"
	cases := []struct {
		name        string
		change      func(*identity.Identity)
		enabled     bool
		wantSetting string
		wantReason  string
	}{
		{"wrong service name", func(v *identity.Identity) {
			v.ServiceName = privateMarker
		}, false, "SERVICE_NAME", "must match the service's fixed logical name"},
		{"wrong namespace", func(v *identity.Identity) {
			v.ServiceNamespace = privateMarker
		}, false, "telemetry identity", "must use the insurance-hub namespace and Go implementation"},
		{"wrong implementation", func(v *identity.Identity) {
			v.Implementation = "java"
		}, false, "telemetry identity", "must use the insurance-hub namespace and Go implementation"},
		{"empty environment", func(v *identity.Identity) {
			v.Environment = ""
		}, false, "DEPLOYMENT_ENVIRONMENT", "must contain 1 through 128 ASCII letters, digits, " +
			"dots, underscores or hyphens"},
		{"overlong instance", func(v *identity.Identity) {
			v.ServiceInstance = strings.Repeat("a", 129)
		}, false, "SERVICE_INSTANCE_ID", "must contain 1 through 128 ASCII letters, digits, " +
			"dots, underscores or hyphens"},
		{"instance with a slash", func(v *identity.Identity) {
			v.ServiceInstance = privateMarker + "/1"
		}, false, "SERVICE_INSTANCE_ID", "must contain 1 through 128 ASCII letters, digits, " +
			"dots, underscores or hyphens"},
		{"all-zero revision", func(v *identity.Identity) {
			v.ServiceVersion = "git-000000000000"
		}, false, "SERVICE_VERSION", canonicalVersionReason},
		{"uppercase hexadecimal", func(v *identity.Identity) {
			v.ServiceVersion = "git-1A2B3C4D5E6F"
		}, false, "SERVICE_VERSION", canonicalVersionReason},
		{"11 hexadecimal characters", func(v *identity.Identity) {
			v.ServiceVersion = "git-1a2b3c4d5e6"
		}, false, "SERVICE_VERSION", canonicalVersionReason},
		{"13 hexadecimal characters", func(v *identity.Identity) {
			v.ServiceVersion = "git-1a2b3c4d5e6f7"
		}, false, "SERVICE_VERSION", canonicalVersionReason},
		{"sha prefix", func(v *identity.Identity) {
			v.ServiceVersion = "sha-1a2b3c4d5e6f"
		}, false, "SERVICE_VERSION", canonicalVersionReason},
		{"non-hexadecimal revision", func(v *identity.Identity) {
			v.ServiceVersion = "git-private-mar"
		}, false, "SERVICE_VERSION", canonicalVersionReason},
		{"development version in local-dev", func(v *identity.Identity) {
			v.Environment, v.ServiceVersion = "local-dev", "development"
		}, false, "SERVICE_VERSION", canonicalVersionReason},
		{"development environment with telemetry", func(v *identity.Identity) {
			v.Environment = "development"
		}, true, "telemetry identity", nonDevelopmentReason},
		{"development version with telemetry", func(v *identity.Identity) {
			v.Environment, v.ServiceVersion = "development", "development"
			v.ServiceInstance = releaseInstance
		}, true, "telemetry identity", nonDevelopmentReason},
		{"local instance with telemetry", func(v *identity.Identity) {
			v.ServiceInstance = "local-4321"
		}, true, "telemetry identity", nonDevelopmentReason},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// given
			value := canonicalIdentity()
			test.change(&value)

			// when
			err := identity.Validate(value, canonicalServiceName, test.enabled)

			// then
			if err == nil {
				t.Fatal("invalid identity accepted")
			}
			validation, ok := errors.AsType[*identity.ValidationError](err)
			if !ok {
				t.Fatalf("error type = %T, want *identity.ValidationError", err)
			}
			if validation.Setting() != test.wantSetting ||
				validation.Reason() != test.wantReason {
				t.Errorf(
					"details = (%q, %q), want (%q, %q)",
					validation.Setting(),
					validation.Reason(),
					test.wantSetting,
					test.wantReason,
				)
			}
			wantMessage := "invalid " + test.wantSetting + ": " + test.wantReason
			if err.Error() != wantMessage {
				t.Errorf(
					"error = %q, want only the setting and fixed reason %q",
					err,
					wantMessage,
				)
			}
		})
	}
}

func TestValidate_WrappedErrorRetainsSafeDetails(t *testing.T) {
	// given
	value := canonicalIdentity()
	value.ServiceVersion = "git-000000000000"

	// when
	err := fmt.Errorf(
		"private-wrapper: %w",
		identity.Validate(value, canonicalServiceName, true),
	)

	// then
	validation, ok := errors.AsType[*identity.ValidationError](err)
	if !ok {
		t.Fatalf("wrapped error type = %T, want identity validation error", err)
	}
	if validation.Setting() != "SERVICE_VERSION" ||
		validation.Reason() != canonicalVersionReason {
		t.Errorf("wrapped details = (%q, %q)", validation.Setting(), validation.Reason())
	}
	if strings.Contains(validation.Error(), "git-000000000000") ||
		strings.Contains(validation.Error(), "private-wrapper") {
		t.Errorf("validator error exposes untrusted text: %v", validation)
	}
}
