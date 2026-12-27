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

	if got.ServiceName != "document-service" {
		t.Errorf("ServiceName = %q, want document-service", got.ServiceName)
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
	if got.RequestTimeout != 4*time.Second || got.ProbeTimeout != 2*time.Second {
		t.Errorf(
			"runtime timeouts = (%v, %v), want (4s, 2s)",
			got.RequestTimeout,
			got.ProbeTimeout,
		)
	}
	if got.MaxReceiveBytes != defaultGRPCBytes || got.MaxSendBytes != defaultGRPCBytes {
		t.Errorf("gRPC limits = %+v, want 24 MiB send and receive", got.GRPC)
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
			map[string]string{kitconfig.EnvShutdownTimeout: "5s"},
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

func TestDevelopmentIdentity_PreservesDocumentDefaults(t *testing.T) {
	// given
	serviceName := DefaultServiceName

	// when
	got := DevelopmentIdentity(serviceName)

	// then
	if got.ServiceNamespace != "insurance-hub" || got.ServiceName != "document-service" ||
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
		kitconfig.EnvGRPCMaxReceiveBytes: "25165825",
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

func TestLoad_EventWorkersDisabledRejectsGenerationSettings(t *testing.T) {
	for _, setting := range []string{
		EnvKafkaBrokers,
		EnvKafkaGroup,
		EnvKafkaRegisteredTopic,
		EnvKafkaCAFile,
		EnvJSReportURL,
		EnvWriterDatabaseURL,
		EnvWriterObjectAccessKey,
		EnvWriterObjectSecretKey,
	} {
		t.Run(setting, func(t *testing.T) {
			// given
			lookup := mapLookup(map[string]string{setting: "private-marker"})

			// when
			_, err := load(lookup)

			// then
			name, reason := kitconfig.ErrorDetails(err)
			if name != setting ||
				reason != "must be unset when event processing is disabled" {
				t.Fatalf("disabled event setting error = (%q, %q)", name, reason)
			}
			if strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("disabled event error exposed value: %v", err)
			}
		})
	}
}

func TestLoad_EventWorkersUseDocumentOwnedCoordinatesAndWriterCredentials(t *testing.T) {
	// given
	values := validEventSettings()

	// when
	got, err := load(mapLookup(values))
	// then
	if err != nil {
		t.Fatal(err)
	}
	if !got.Events.Enabled || len(got.Events.Brokers) != 1 ||
		got.Events.Brokers[0] != "local-dev-kafka-kafka-bootstrap.local-dev-all.svc.cluster.local:9093" ||
		got.Events.Group != "document-service" ||
		got.Events.RegisteredTopic != "policy-registered" ||
		got.Events.JSReportOrigin.String() !=
			"http://local-dev-jsreport.local-dev-all.svc.cluster.local:5488" {
		t.Fatalf("event coordinates = %+v", got.Events)
	}
	if got.Events.WriterDatabase.URL.Value() != values[EnvWriterDatabaseURL] ||
		got.Events.WriterObjectStore.AccessKey.Value() != values[EnvWriterObjectAccessKey] ||
		got.Events.WriterObjectStore.SecretKey.Value() != values[EnvWriterObjectSecretKey] ||
		got.Events.RendererConnectTimeout != 2*time.Second ||
		got.Events.RendererRequestTimeout != 8*time.Second ||
		got.Events.UploadTimeout != 8*time.Second {
		t.Fatalf("event writer settings = %+v", got.Events)
	}
}

func TestLoad_EventWorkersAcceptQATargets(t *testing.T) {
	// given
	values := validEventSettings()
	values[kitconfig.EnvDeploymentEnvironment] = "qa"
	values[EnvKafkaBrokers] = "qa-kafka-kafka-bootstrap.qa-data.svc.cluster.local:9093"
	values[EnvJSReportURL] = "http://qa-jsreport.qa-svc.svc.cluster.local:5488"

	// when
	got, err := load(mapLookup(values))
	// then
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Events.Brokers) != 1 ||
		got.Events.Brokers[0] != "qa-kafka-kafka-bootstrap.qa-data.svc.cluster.local:9093" ||
		got.Events.JSReportOrigin.String() !=
			"http://qa-jsreport.qa-svc.svc.cluster.local:5488" {
		t.Fatalf("QA event coordinates = %+v", got.Events)
	}
}

func TestLoad_EventWorkersRejectUnsupportedDeploymentEnvironment(t *testing.T) {
	// given
	values := validEventSettings()
	values[kitconfig.EnvDeploymentEnvironment] = "staging"

	// when
	_, err := load(mapLookup(values))

	// then
	setting, _ := kitconfig.ErrorDetails(err)
	if setting != kitconfig.EnvDeploymentEnvironment ||
		strings.Contains(err.Error(), "staging") {
		t.Fatalf("unsupported event environment rejection = (%q, %v)", setting, err)
	}
}

func TestLoad_EventWorkersRejectInvalidCoordinatesWithoutEchoingValues(t *testing.T) {
	tests := []struct {
		name    string
		setting string
		value   string
	}{
		{"invalid brokers", EnvKafkaBrokers, "private-marker"},
		{"foreign brokers", EnvKafkaBrokers, "kafka.example:9093"},
		{"foreign group", EnvKafkaGroup, "private-marker"},
		{"retired group", EnvKafkaGroup, "documents-service"},
		{"foreign topic", EnvKafkaRegisteredTopic, "private-marker"},
		{"renderer HTTPS", EnvJSReportURL, "https://private-marker:5488"},
		{"renderer host", EnvJSReportURL, "http://private-marker:5488"},
		{"renderer path", EnvJSReportURL, "http://private-marker:5488/private"},
		{"renderer port", EnvJSReportURL, "http://private-marker:5489"},
		{"writer database", EnvWriterDatabaseURL, "private-marker"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// given
			values := validEventSettings()
			values[test.setting] = test.value

			// when
			_, err := load(mapLookup(values))

			// then
			setting, _ := kitconfig.ErrorDetails(err)
			if setting != test.setting ||
				strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("unsafe event setting rejection = (%q, %v)", setting, err)
			}
		})
	}
}

func validEventSettings() map[string]string {
	return map[string]string{
		kitconfig.EnvDeploymentEnvironment: "local-dev",
		kitconfig.EnvServiceVersion:        "git-000000000001",
		EnvEventWorkersEnabled:             "true",
		EnvKafkaBrokers:                    "local-dev-kafka-kafka-bootstrap.local-dev-all.svc.cluster.local:9093",
		EnvKafkaCAFile:                     "/var/run/document/kafka/ca.crt",
		EnvJSReportURL:                     "http://local-dev-jsreport.local-dev-all.svc.cluster.local:5488",
		EnvWriterDatabaseURL:               "postgres://writer:synthetic@127.0.0.1:5432/document?sslmode=disable",
		EnvWriterObjectAccessKey:           "synthetic-writer",
		EnvWriterObjectSecretKey:           "synthetic-writer-secret",
	}
}

func mapLookup(values map[string]string) lookupEnv {
	merged := map[string]string{
		databaseURLSetting:     "postgres://reader:synthetic@127.0.0.1:5432/document?sslmode=disable",
		objectEndpointSetting:  "http://127.0.0.1:9000",
		objectAccessKeySetting: "synthetic-access",
		objectSecretKeySetting: "synthetic-secret",
	}
	for name, value := range values {
		merged[name] = value
	}
	return func(name string) (string, bool) {
		value, exists := merged[name]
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
		{"oversized receive limit", kitconfig.EnvGRPCMaxReceiveBytes, "25165825"},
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
