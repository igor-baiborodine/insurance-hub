package identity

import "strings"

const canonicalVersionReason = "must use git- followed by 12 lowercase hexadecimal " +
	"characters with at least one nonzero character outside development"

// Validate applies the canonical deployment identity policy of Insurance Hub Go
// services. The caller supplies its fixed logical service name. Every environment
// except development requires a version of git- followed by 12 lowercase
// hexadecimal characters, at least one of them nonzero. Enabled telemetry requires
// an explicit non-development environment, version and instance. A failure is a
// *ValidationError that carries only a setting name and a fixed reason.
func Validate(value Identity, serviceName string, telemetryEnabled bool) error {
	if value.ServiceName != serviceName {
		return invalid(serviceNameSetting, "must match the service's fixed logical name")
	}
	if value.ServiceNamespace != "insurance-hub" || value.Implementation != "go" {
		return invalid(
			"telemetry identity",
			"must use the insurance-hub namespace and Go implementation",
		)
	}
	for _, field := range []struct{ setting, value string }{
		{serviceNameSetting, value.ServiceName},
		{environmentSetting, value.Environment},
		{serviceVersionSetting, value.ServiceVersion},
		{serviceInstanceSetting, value.ServiceInstance},
	} {
		if !validIdentityValue(field.value) {
			return invalid(
				field.setting,
				"must contain 1 through 128 ASCII letters, digits, dots, underscores or hyphens",
			)
		}
	}
	if value.Environment != "development" && !validCanonicalVersion(value.ServiceVersion) {
		return invalid(serviceVersionSetting, canonicalVersionReason)
	}
	if telemetryEnabled &&
		(value.Environment == "development" || value.ServiceVersion == "development" ||
			strings.HasPrefix(value.ServiceInstance, "local-")) {
		return invalid(
			"telemetry identity",
			"must use explicit non-development environment, version and instance when enabled",
		)
	}
	return nil
}

func validIdentityValue(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '.' && char != '_' && char != '-' {
			return false
		}
	}
	return true
}

func validCanonicalVersion(value string) bool {
	revision, ok := strings.CutPrefix(value, "git-")
	if !ok || len(revision) != 12 {
		return false
	}
	nonzero := false
	for _, char := range revision {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
		if char != '0' {
			nonzero = true
		}
	}
	return nonzero
}
