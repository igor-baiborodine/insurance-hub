package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	kitconfig "github.com/igor-baiborodine/insurance-hub/libs/servicekit/config"
)

const canonicalVersionReason = "must use git- followed by 12 lowercase hexadecimal " +
	"characters with at least one nonzero character outside development"

func TestLoad_Defaults(t *testing.T) {
	// given
	lookup := mapLookup(nil)

	// when
	got, err := load(lookup)
	// then
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}

	if got.ServiceName != "policy-service" {
		t.Errorf("ServiceName = %q, want policy-service", got.ServiceName)
	}
	if got.GRPCAddress.String() != "127.0.0.1:9090" {
		t.Errorf("GRPCAddress = %q, want 127.0.0.1:9090", got.GRPCAddress)
	}
	if got.HTTPAddress.String() != "127.0.0.1:8080" {
		t.Errorf("HTTPAddress = %q, want 127.0.0.1:8080", got.HTTPAddress)
	}
	if got.HealthAddress.String() != "127.0.0.1:8081" {
		t.Errorf("HealthAddress = %q, want 127.0.0.1:8081", got.HealthAddress)
	}
	if got.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want INFO", got.LogLevel)
	}
	if got.ShutdownTimeout != 10*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 10s", got.ShutdownTimeout)
	}
	if got.RequestTimeout != 8*time.Second || got.ProbeTimeout != 2*time.Second {
		t.Errorf(
			"runtime timeouts = (%v, %v), want (8s, 2s)",
			got.RequestTimeout,
			got.ProbeTimeout,
		)
	}
	if got.MaxReceiveBytes != 1048576 || got.MaxSendBytes != 8388608 {
		t.Errorf("gRPC limits = %+v, want 1048576 receive and 8388608 send", got.GRPC)
	}
	if got.HTTPMaxHeaderBytes != 16384 || got.HTTPMaxBodyBytes != 4096 ||
		got.ReadHeaderTimeout != 5*time.Second || got.ReadTimeout != 10*time.Second ||
		got.WriteTimeout != 10*time.Second || got.IdleTimeout != 30*time.Second {
		t.Errorf("HTTP settings = %+v", got)
	}
	if got.Enabled {
		t.Error("Telemetry.Enabled = true, want false")
	}
	if got.ExporterEndpoint != nil {
		t.Errorf(
			"Telemetry.ExporterEndpoint = %v, want nil",
			got.ExporterEndpoint,
		)
	}
	if got.ExporterTimeout != 2*time.Second {
		t.Errorf("Telemetry.ExporterTimeout = %v, want 2s", got.ExporterTimeout)
	}
}

func TestLoad_ServiceNamePolicy(t *testing.T) {
	t.Run("explicit fixed name accepted", func(t *testing.T) {
		// given
		lookup := mapLookup(map[string]string{kitconfig.EnvServiceName: DefaultServiceName})

		// when
		got, err := load(lookup)
		// then
		if err != nil {
			t.Fatalf("load fixed service name: %v", err)
		}
		if got.ServiceName != DefaultServiceName {
			t.Errorf("ServiceName = %q, want %q", got.ServiceName, DefaultServiceName)
		}
	})

	t.Run("foreign name rejected safely", func(t *testing.T) {
		// given
		const foreignName = "foreign-service"
		lookup := mapLookup(map[string]string{kitconfig.EnvServiceName: foreignName})

		// when
		_, err := load(lookup)

		// then
		if err == nil {
			t.Fatal("foreign service name accepted")
		}
		setting, reason := kitconfig.ErrorDetails(err)
		if setting != kitconfig.EnvServiceName ||
			reason != "must match the service's fixed logical name" {
			t.Errorf("safe details = (%q, %q)", setting, reason)
		}
		if strings.Contains(err.Error(), foreignName) {
			t.Errorf("error exposes foreign service name: %q", err)
		}
	})
}

func TestLoad_RejectsHTTPBoundsRelationshipsAndListenerCollisions(t *testing.T) {
	// given
	tests := []struct {
		name    string
		values  map[string]string
		setting string
	}{
		{
			"header bound",
			map[string]string{kitconfig.EnvHTTPMaxHeaderBytes: "1023"},
			kitconfig.EnvHTTPMaxHeaderBytes,
		},
		{
			"body bound",
			map[string]string{kitconfig.EnvHTTPMaxBodyBytes: "1048577"},
			kitconfig.EnvHTTPMaxBodyBytes,
		},
		{
			"header after read",
			map[string]string{kitconfig.EnvHTTPReadHeaderTimeout: "11s"},
			kitconfig.EnvHTTPReadHeaderTimeout,
		},
		{
			"read after write",
			map[string]string{kitconfig.EnvHTTPReadTimeout: "11s"},
			kitconfig.EnvHTTPReadTimeout,
		},
		{
			"request reaches write",
			map[string]string{kitconfig.EnvRequestTimeout: "10s"},
			kitconfig.EnvRequestTimeout,
		},
		{
			"shutdown omits exporter reserve",
			map[string]string{kitconfig.EnvShutdownTimeout: "9s"},
			kitconfig.EnvShutdownTimeout,
		},
		{
			"HTTP and gRPC collide",
			map[string]string{kitconfig.EnvHTTPAddress: "127.0.0.1:9090"},
			kitconfig.EnvGRPCAddress,
		},
		{
			"HTTP and health collide",
			map[string]string{kitconfig.EnvHTTPAddress: "127.0.0.1:8081"},
			kitconfig.EnvHealthAddress,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// when
			_, err := load(mapLookup(test.values))
			// then
			if err == nil {
				t.Fatal("invalid settings accepted")
			}
			setting, _ := kitconfig.ErrorDetails(err)
			if setting != test.setting {
				t.Errorf("setting = %q, want %q: %v", setting, test.setting, err)
			}
		})
	}
	// given
	values := map[string]string{
		kitconfig.EnvHTTPAddress:   "127.0.0.1:0",
		kitconfig.EnvGRPCAddress:   "127.0.0.1:0",
		kitconfig.EnvHealthAddress: "127.0.0.1:0",
	}
	// when
	_, err := load(mapLookup(values))
	// then
	if err != nil {
		t.Fatalf("port-zero listeners rejected: %v", err)
	}
}

func TestDevelopmentIdentity_PreservesPolicyDefaults(t *testing.T) {
	// given
	serviceName := "copy-service"

	// when
	got := DevelopmentIdentity(serviceName)

	// then
	if got.ServiceNamespace != "insurance-hub" || got.ServiceName != serviceName ||
		got.ServiceVersion != "development" || got.Environment != "development" ||
		got.Implementation != "go" || got.ServiceInstance != fmt.Sprintf("local-%d", os.Getpid()) {
		t.Errorf("development identity = %+v", got.Identity)
	}
}

func TestLoad_NonDevelopmentVersionPolicy(t *testing.T) {
	t.Run("canonical test identity accepted", func(t *testing.T) {
		// given
		lookup := mapLookup(map[string]string{
			kitconfig.EnvDeploymentEnvironment: "test",
			kitconfig.EnvServiceVersion:        "git-000000000001",
			kitconfig.EnvServiceInstanceID:     "test-instance",
		})

		// when
		got, err := load(lookup)
		// then
		if err != nil {
			t.Fatalf("load canonical test identity: %v", err)
		}
		if got.Identity.Environment != "test" ||
			got.Identity.ServiceVersion != "git-000000000001" ||
			got.Identity.ServiceInstance != "test-instance" {
			t.Errorf("unexpected test identity: %+v", got.Identity)
		}
	})

	t.Run("development environment is exempt", func(t *testing.T) {
		// given
		lookup := mapLookup(map[string]string{
			kitconfig.EnvDeploymentEnvironment: "development",
			kitconfig.EnvServiceVersion:        "local-revision",
			kitconfig.EnvServiceInstanceID:     "synthetic-instance",
		})

		// when
		_, err := load(lookup)
		// then
		if err != nil {
			t.Fatalf("development version override rejected: %v", err)
		}
	})

	for _, test := range []struct{ name, environment, version, reason string }{
		{"old prefix", "test", "sha-123456789abc", canonicalVersionReason},
		{"short suffix", "test", "git-123456789ab", canonicalVersionReason},
		{"long suffix", "test", "git-123456789abcd", canonicalVersionReason},
		{"uppercase hex", "test", "git-ABCDEF123456", canonicalVersionReason},
		{"nonhex suffix", "test", "git-123456789abg", canonicalVersionReason},
		{
			"padded version",
			"test",
			" git-123456789abc",
			"must contain 1 through 128 ASCII letters, digits, dots, underscores or hyphens",
		},
		{"zero version", "test", "git-000000000000", canonicalVersionReason},
		{"development version in local-dev", "local-dev", "development", canonicalVersionReason},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			lookup := mapLookup(map[string]string{
				kitconfig.EnvDeploymentEnvironment: test.environment,
				kitconfig.EnvServiceVersion:        test.version,
				kitconfig.EnvServiceInstanceID:     "test-instance",
			})

			// when
			_, err := load(lookup)

			// then
			if err == nil {
				t.Fatal("invalid non-development version accepted")
			}
			setting, reason := kitconfig.ErrorDetails(err)
			if setting != kitconfig.EnvServiceVersion || reason != test.reason {
				t.Errorf("safe details = (%q, %q)", setting, reason)
			}
			if want := "invalid " + kitconfig.EnvServiceVersion + ": " + test.reason; err.Error() != want {
				t.Errorf("error = %q, want only the setting and fixed reason", err)
			}
		})
	}
}

func TestLoad_GRPCFailurePreservesFirstErrorOrder(t *testing.T) {
	// given
	values := map[string]string{
		kitconfig.EnvGRPCMaxReceiveBytes: "16777217",
		kitconfig.EnvGRPCMaxSendBytes:    "0",
	}

	// when
	_, err := load(mapLookup(values))

	// then
	if err == nil {
		t.Fatal("invalid receive limit accepted")
	}
	setting, _ := kitconfig.ErrorDetails(err)
	if setting != "GRPC_MAX_RECV_BYTES" {
		t.Errorf("first error setting = %q, want GRPC_MAX_RECV_BYTES", setting)
	}
}

func TestLoad_ValidOverrides(t *testing.T) {
	// given
	values := map[string]string{
		kitconfig.EnvDeploymentEnvironment:    "test",
		kitconfig.EnvServiceVersion:           "git-000000000001",
		kitconfig.EnvServiceInstanceID:        "test-instance",
		kitconfig.EnvServiceName:              DefaultServiceName,
		kitconfig.EnvGRPCAddress:              "[::1]:0",
		kitconfig.EnvHealthAddress:            "localhost:0",
		kitconfig.EnvLogLevel:                 "DEBUG+2",
		kitconfig.EnvShutdownTimeout:          "15s",
		kitconfig.EnvOTELEnabled:              "true",
		kitconfig.EnvOTELExporterOTLPEndpoint: "https://alloy.monitoring.svc:4317/",
		kitconfig.EnvOTELExporterOTLPTimeout:  "750ms",
	}

	// when
	got, err := load(mapLookup(values))
	// then
	if err != nil {
		t.Fatalf("load overrides: %v", err)
	}

	if got.ServiceName != DefaultServiceName || got.GRPCAddress.String() != "[::1]:0" ||
		got.HealthAddress.String() != "localhost:0" {
		t.Errorf("unexpected identity or addresses: %+v", got)
	}
	if got.LogLevel != slog.LevelDebug+2 {
		t.Errorf("LogLevel = %v, want DEBUG+2", got.LogLevel)
	}
	if got.ShutdownTimeout != 15*time.Second ||
		got.ExporterTimeout != 750*time.Millisecond {
		t.Errorf("unexpected durations: %+v", got)
	}
	if !got.Enabled || got.ExporterEndpoint.String() !=
		"https://alloy.monitoring.svc:4317" {
		t.Errorf("unexpected telemetry: %+v", got.Telemetry)
	}
}

func TestLoad_RejectsInvalidSettingsWithoutEchoingValues(t *testing.T) {
	// given
	const privateMarker = "private-marker"
	tests := []struct {
		name    string
		values  map[string]string
		setting string
	}{
		{
			name:    "empty service",
			values:  map[string]string{kitconfig.EnvServiceName: ""},
			setting: kitconfig.EnvServiceName,
		},
		{
			name:    "empty grpc address",
			values:  map[string]string{kitconfig.EnvGRPCAddress: ""},
			setting: kitconfig.EnvGRPCAddress,
		},
		{
			name:    "malformed grpc address",
			values:  map[string]string{kitconfig.EnvGRPCAddress: privateMarker},
			setting: kitconfig.EnvGRPCAddress,
		},
		{
			name:    "malformed health address",
			values:  map[string]string{kitconfig.EnvHealthAddress: "localhost"},
			setting: kitconfig.EnvHealthAddress,
		},
		{
			name:    "empty log level",
			values:  map[string]string{kitconfig.EnvLogLevel: ""},
			setting: kitconfig.EnvLogLevel,
		},
		{
			name:    "unsupported log level",
			values:  map[string]string{kitconfig.EnvLogLevel: privateMarker},
			setting: kitconfig.EnvLogLevel,
		},
		{
			name:    "empty shutdown timeout",
			values:  map[string]string{kitconfig.EnvShutdownTimeout: ""},
			setting: kitconfig.EnvShutdownTimeout,
		},
		{
			name:    "invalid shutdown timeout",
			values:  map[string]string{kitconfig.EnvShutdownTimeout: "later"},
			setting: kitconfig.EnvShutdownTimeout,
		},
		{
			name:    "zero shutdown timeout",
			values:  map[string]string{kitconfig.EnvShutdownTimeout: "0s"},
			setting: kitconfig.EnvShutdownTimeout,
		},
		{
			name:    "empty telemetry flag",
			values:  map[string]string{kitconfig.EnvOTELEnabled: ""},
			setting: kitconfig.EnvOTELEnabled,
		},
		{
			name:    "invalid telemetry flag",
			values:  map[string]string{kitconfig.EnvOTELEnabled: privateMarker},
			setting: kitconfig.EnvOTELEnabled,
		},
		{
			name:    "empty exporter timeout",
			values:  map[string]string{kitconfig.EnvOTELExporterOTLPTimeout: ""},
			setting: kitconfig.EnvOTELExporterOTLPTimeout,
		},
		{
			name:    "negative exporter timeout",
			values:  map[string]string{kitconfig.EnvOTELExporterOTLPTimeout: "-1s"},
			setting: kitconfig.EnvOTELExporterOTLPTimeout,
		},
		{
			name:    "missing enabled endpoint",
			values:  map[string]string{kitconfig.EnvOTELEnabled: "true"},
			setting: kitconfig.EnvOTELExporterOTLPEndpoint,
		},
		{
			name: "empty enabled endpoint",
			values: map[string]string{
				kitconfig.EnvOTELEnabled:              "true",
				kitconfig.EnvOTELExporterOTLPEndpoint: "",
			},
			setting: kitconfig.EnvOTELExporterOTLPEndpoint,
		},
		{
			name: "endpoint credentials",
			values: map[string]string{
				kitconfig.EnvOTELEnabled:              "true",
				kitconfig.EnvOTELExporterOTLPEndpoint: "http://user:" + privateMarker + "@127.0.0.1:4317",
			},
			setting: kitconfig.EnvOTELExporterOTLPEndpoint,
		},
		{
			name: "endpoint HTTP trace path",
			values: map[string]string{
				kitconfig.EnvOTELEnabled:              "true",
				kitconfig.EnvOTELExporterOTLPEndpoint: "http://127.0.0.1:4317/v1/traces?token=" + privateMarker,
			},
			setting: kitconfig.EnvOTELExporterOTLPEndpoint,
		},
		{
			name: "endpoint unsupported scheme",
			values: map[string]string{
				kitconfig.EnvOTELEnabled:              "true",
				kitconfig.EnvOTELExporterOTLPEndpoint: "ftp://" + privateMarker + ":4317",
			},
			setting: kitconfig.EnvOTELExporterOTLPEndpoint,
		},
		{
			name: "endpoint missing port",
			values: map[string]string{
				kitconfig.EnvOTELEnabled:              "true",
				kitconfig.EnvOTELExporterOTLPEndpoint: "http://" + privateMarker,
			},
			setting: kitconfig.EnvOTELExporterOTLPEndpoint,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// given
			lookup := mapLookup(test.values)

			// when
			_, err := load(lookup)

			// then
			if err == nil {
				t.Fatal("load returned nil error")
			}
			if !strings.Contains(err.Error(), test.setting) {
				t.Errorf("error %q does not name %s", err, test.setting)
			}
			if strings.Contains(err.Error(), privateMarker) {
				t.Errorf("error exposes private marker: %q", err)
			}
		})
	}
}

func TestLoad_AllowsEmptyEndpointWhenTelemetryIsDisabled(t *testing.T) {
	// given
	lookup := mapLookup(map[string]string{kitconfig.EnvOTELExporterOTLPEndpoint: ""})

	// when
	got, err := load(lookup)
	// then
	if err != nil {
		t.Fatalf("load disabled telemetry: %v", err)
	}
	if got.ExporterEndpoint != nil {
		t.Errorf(
			"Telemetry.ExporterEndpoint = %v, want nil",
			got.ExporterEndpoint,
		)
	}
}

func mapLookup(values map[string]string) lookupEnv {
	return func(name string) (string, bool) {
		value, exists := values[name]
		return value, exists
	}
}

func TestLoad_RuntimeBoundsAndIdentity(t *testing.T) {
	// given
	valid := map[string]string{
		kitconfig.EnvOTELEnabled:              "true",
		kitconfig.EnvOTELExporterOTLPEndpoint: "http://127.0.0.1:4317",
		kitconfig.EnvDeploymentEnvironment:    "staging",
		kitconfig.EnvServiceVersion:           "git-123456789abc",
		kitconfig.EnvServiceInstanceID:        "instance-123",
		kitconfig.EnvRequestTimeout:           "3s",
		kitconfig.EnvProbeTimeout:             "250ms",
		kitconfig.EnvGRPCMaxReceiveBytes:      "2048",
		kitconfig.EnvGRPCMaxSendBytes:         "4096",
	}
	cases := []struct{ name, setting, value string }{
		{"missing environment", kitconfig.EnvDeploymentEnvironment, ""},
		{"development environment", kitconfig.EnvDeploymentEnvironment, "development"},
		{"development version", kitconfig.EnvServiceVersion, "development"},
		{"local instance", kitconfig.EnvServiceInstanceID, "local-123"},
		{"padded service", kitconfig.EnvServiceName, " service "},
		{"control character", kitconfig.EnvServiceInstanceID, "private-marker\n"},
		{"zero request timeout", kitconfig.EnvRequestTimeout, "0s"},
		{"negative probe timeout", kitconfig.EnvProbeTimeout, "-1s"},
		{"oversized receive limit", kitconfig.EnvGRPCMaxReceiveBytes, "16777217"},
		{"zero send limit", kitconfig.EnvGRPCMaxSendBytes, "0"},
		{"export exceeds shutdown", kitconfig.EnvShutdownTimeout, "1s"},
	}
	// when
	got, err := load(mapLookup(valid))
	// then
	if err != nil {
		t.Fatal(err)
	}
	if got.Identity.Environment != "staging" || got.RequestTimeout != 3*time.Second ||
		got.ProbeTimeout != 250*time.Millisecond || got.MaxReceiveBytes != 2048 || got.MaxSendBytes != 4096 {
		t.Fatalf("unexpected runtime configuration: %+v", got)
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// given
			values := make(map[string]string, len(valid)+1)
			for key, value := range valid {
				values[key] = value
			}
			values[test.setting] = test.value
			// when
			_, err := load(mapLookup(values))
			// then
			if err == nil || strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("unsafe or absent rejection: %v", err)
			}
		})
	}
}

func TestErrorDetails_UsesOnlyValidatorOwnedFields(t *testing.T) {
	// given
	_, validation := load(mapLookup(map[string]string{kitconfig.EnvRequestTimeout: "0s"}))
	if validation == nil {
		t.Fatal("invalid duration accepted")
	}
	cases := []struct {
		name            string
		err             error
		setting, reason string
	}{
		{"invalid duration", validation, "REQUEST_TIMEOUT", "must be a positive duration"},
		{
			"wrapped validation",
			fmt.Errorf("private-wrapper: %w", validation),
			"REQUEST_TIMEOUT",
			"must be a positive duration",
		},
		{
			"unknown error",
			errors.New("private-marker"),
			"unknown",
			"could not load configuration",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// when
			setting, reason := kitconfig.ErrorDetails(test.err)
			// then
			if setting != test.setting || reason != test.reason {
				t.Errorf(
					"safe details = (%q, %q), want (%q, %q)",
					setting,
					reason,
					test.setting,
					test.reason,
				)
			}
		})
	}
}

const validDatabaseURL = "postgresql://go_policy_writer:secret@local-dev-postgres-policy-rw." +
	"local-dev-all.svc.cluster.local:5432/policy" +
	"?sslmode=verify-full&sslrootcert=/etc/policy-service/postgres/ca.crt"

func TestLoad_DatabaseIsOptionalAndRedacted(t *testing.T) {
	// when
	absent, absentErr := load(mapLookup(map[string]string{}))
	present, presentErr := load(mapLookup(map[string]string{
		databaseURLSetting: validDatabaseURL, databaseMaxConnsSetting: "2",
		databaseQuerySetting: "500ms", databaseAcquireSetting: "250ms",
		startupTimeoutSetting: "15s",
	}))

	// then
	if absentErr != nil || absent.Database.Configured() {
		t.Fatalf("absent database: %+v (%v)", absent.Database, absentErr)
	}
	if presentErr != nil || !present.Database.Configured() ||
		present.Database.URL.Value() != validDatabaseURL ||
		present.Database.MaxConnections != 2 ||
		present.Database.ConnectTimeout != 3*time.Second ||
		present.Database.AcquireTimeout != 250*time.Millisecond ||
		present.Database.QueryTimeout != 500*time.Millisecond ||
		present.StartupTimeout != 15*time.Second {
		t.Fatalf("configured database: %+v (%v)", present.Database, presentErr)
	}
	if absent.Database.AcquireTimeout != time.Second ||
		absent.StartupTimeout != 10*time.Second {
		t.Fatalf("default bounds: acquire=%s startup=%s",
			absent.Database.AcquireTimeout, absent.StartupTimeout)
	}
	if formatted := fmt.Sprintf("%v %+v %#v", present.Database.URL, present.Database,
		present.Database.URL); strings.Contains(formatted, "secret") {
		t.Fatalf("database credential leaked: %s", formatted)
	}
}

func TestLoad_EventPublisherIsOptInAndTyped(t *testing.T) {
	// given
	values := map[string]string{
		databaseURLSetting:     validDatabaseURL,
		eventPublisherSetting:  "true",
		kafkaBrokersSetting:    "kafka-a.example:9093, kafka-b.example:9093",
		kafkaRegisteredSetting: defaultRegisteredTopic,
		kafkaTerminatedSetting: defaultTerminatedTopic,
		kafkaCAFileSetting:     "/etc/policy-service/kafka/ca.crt",
		kafkaPublishSetting:    "2s",
	}

	// when
	got, err := load(mapLookup(values))
	// then
	if err != nil {
		t.Fatal(err)
	}
	if !got.Events.Enabled || len(got.Events.Brokers) != 2 ||
		got.Events.RegisteredTopic != defaultRegisteredTopic ||
		got.Events.TerminatedTopic != defaultTerminatedTopic ||
		got.Events.CAFile != values[kafkaCAFileSetting] ||
		got.Events.PublishTimeout != 2*time.Second {
		t.Fatalf("event settings = %+v", got.Events)
	}
}

func TestLoad_EventPublisherRejectsIncompleteOrIgnoredSettings(t *testing.T) {
	// given
	valid := map[string]string{
		databaseURLSetting:    validDatabaseURL,
		eventPublisherSetting: "true",
		kafkaBrokersSetting:   "kafka.example:9093",
		kafkaCAFileSetting:    "/etc/policy-service/kafka/ca.crt",
	}
	tests := []struct {
		name    string
		setting string
		change  func(map[string]string)
	}{
		{
			"database", databaseURLSetting,
			func(values map[string]string) { delete(values, databaseURLSetting) },
		},
		{
			"brokers", kafkaBrokersSetting,
			func(values map[string]string) { delete(values, kafkaBrokersSetting) },
		},
		{
			"broker address",
			kafkaBrokersSetting,
			func(values map[string]string) { values[kafkaBrokersSetting] = "missing-port" },
		},
		{
			"foreign registration topic",
			kafkaRegisteredSetting,
			func(values map[string]string) { values[kafkaRegisteredSetting] = "foreign-topic" },
		},
		{
			"foreign termination topic",
			kafkaTerminatedSetting,
			func(values map[string]string) { values[kafkaTerminatedSetting] = "foreign-topic" },
		},
		{
			"CA", kafkaCAFileSetting,
			func(values map[string]string) { delete(values, kafkaCAFileSetting) },
		},
		{
			"drain budget", kafkaPublishSetting,
			func(values map[string]string) { values[kafkaPublishSetting] = "8s" },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			values := make(map[string]string, len(valid))
			for key, value := range valid {
				values[key] = value
			}
			test.change(values)

			// when
			_, err := load(mapLookup(values))

			// then
			if err == nil {
				t.Fatal("invalid event publisher settings accepted")
			}
			setting, _ := kitconfig.ErrorDetails(err)
			if setting != test.setting {
				t.Fatalf("setting = %q, want %q: %v", setting, test.setting, err)
			}
		})
	}

	// when
	_, err := load(mapLookup(map[string]string{kafkaBrokersSetting: "kafka.example:9093"}))

	// then
	if setting, _ := kitconfig.ErrorDetails(err); setting != kafkaBrokersSetting {
		t.Fatalf("ignored disabled setting = %q (%v)", setting, err)
	}
}

func TestLoad_RejectsUnsafeDatabaseSettings(t *testing.T) {
	for _, test := range []struct{ name, setting, value, reason string }{
		{"empty URL", databaseURLSetting, " ", "must not be empty"},
		{
			"other database", databaseURLSetting,
			strings.Replace(validDatabaseURL, "/policy?", "/pricing?", 1), "Policy database",
		},
		{
			"relaxed TLS", databaseURLSetting,
			strings.Replace(validDatabaseURL, "verify-full", "require", 1), "TLS hostname",
		},
		{
			"missing CA", databaseURLSetting,
			strings.Replace(validDatabaseURL, "&sslrootcert=/etc/policy-service/postgres/ca.crt",
				"", 1), "TLS hostname",
		},
		{"query beyond probe", databaseQuerySetting, "3s", "must not exceed PROBE_TIMEOUT"},
		{"zero acquire", databaseAcquireSetting, "0s", databaseAcquireSetting},
		{"zero startup", startupTimeoutSetting, "0s", startupTimeoutSetting},
		{"oversized pool", databaseMaxConnsSetting, "17", databaseMaxConnsSetting},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			values := map[string]string{databaseURLSetting: validDatabaseURL}
			values[test.setting] = test.value

			// when
			_, err := load(mapLookup(values))

			// then
			if err == nil || !strings.Contains(err.Error(), test.reason) ||
				strings.Contains(err.Error(), "secret") {
				t.Fatalf("expected redacted refusal %q, got %v", test.reason, err)
			}
		})
	}
}

func TestLoad_ProvidersAreOptionalAsAPair(t *testing.T) {
	// when
	absent, absentErr := load(mapLookup(map[string]string{}))
	present, presentErr := load(mapLookup(map[string]string{
		productTargetSetting:   "product-service.local-dev-all.svc.cluster.local:9090",
		pricingTargetSetting:   "pricing-service:9090",
		providerTimeoutSetting: "1500ms",
	}))

	// then
	if absentErr != nil || absent.Providers.Configured() ||
		absent.Providers.CallTimeout != 3*time.Second {
		t.Fatalf("absent providers: %+v (%v)", absent.Providers, absentErr)
	}
	if presentErr != nil || !present.Providers.Configured() ||
		present.Providers.ProductTarget != "product-service.local-dev-all.svc.cluster.local:9090" ||
		present.Providers.PricingTarget != "pricing-service:9090" ||
		present.Providers.CallTimeout != 1500*time.Millisecond {
		t.Fatalf("configured providers: %+v (%v)", present.Providers, presentErr)
	}
}

func TestLoad_BusinessTimeZone(t *testing.T) {
	// when
	defaulted, defaultErr := load(mapLookup(nil))

	// then
	if defaultErr != nil || defaulted.BusinessTimeZone.String() != "UTC" {
		t.Errorf("default zone = %v (%v)", defaulted.BusinessTimeZone, defaultErr)
	}
	for _, name := range []string{"America/Toronto", "UTC"} {
		t.Run(name, func(t *testing.T) {
			// when
			got, err := load(mapLookup(map[string]string{businessZoneSetting: name}))

			// then
			if err != nil || got.BusinessTimeZone.String() != name {
				t.Errorf("configured zone = %v (%v)", got.BusinessTimeZone, err)
			}
		})
	}
	for _, name := range []string{"Mars/Base", "Local"} {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := load(mapLookup(map[string]string{businessZoneSetting: name}))

			// then
			if err == nil {
				t.Fatal("invalid business zone accepted")
			}
			want := "invalid " + businessZoneSetting + ": must be an IANA time zone name"
			if setting, _ := kitconfig.ErrorDetails(
				err,
			); setting != businessZoneSetting ||
				err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestLoad_RejectsInvalidProviderSettings(t *testing.T) {
	for _, test := range []struct {
		name   string
		values map[string]string
		reason string
	}{
		{
			"product without pricing",
			map[string]string{productTargetSetting: "product-service:9090"},
			"must be supplied together with " + pricingTargetSetting,
		},
		{
			"pricing without product",
			map[string]string{pricingTargetSetting: "pricing-service:9090"},
			"must be supplied together with " + pricingTargetSetting,
		},
		{
			"missing port",
			map[string]string{productTargetSetting: "product-service", pricingTargetSetting: "p:1"},
			"must be a host:port gRPC target",
		},
		{
			"scheme target",
			map[string]string{
				productTargetSetting: "dns:///product-service:9090",
				pricingTargetSetting: "pricing-service:9090",
			},
			"must be a host:port gRPC target",
		},
		{
			"zero port",
			map[string]string{productTargetSetting: "product:0", pricingTargetSetting: "p:1"},
			"must use a valid port",
		},
		{
			"calls exceed request budget",
			map[string]string{
				productTargetSetting:   "product-service:9090",
				pricingTargetSetting:   "pricing-service:9090",
				providerTimeoutSetting: "4s",
			},
			"must leave both provider calls within REQUEST_TIMEOUT",
		},
		{"invalid timeout", map[string]string{providerTimeoutSetting: "0s"}, providerTimeoutSetting},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			_, err := load(mapLookup(test.values))

			// then
			if err == nil || !strings.Contains(err.Error(), test.reason) {
				t.Fatalf("expected refusal %q, got %v", test.reason, err)
			}
		})
	}
}
