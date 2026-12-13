package config

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	kitconfig "github.com/igor-baiborodine/insurance-hub/libs/servicekit/config"
)

const canonicalVersionReason = "must use git- followed by 12 lowercase hexadecimal " +
	"characters with at least one nonzero character outside development"

const testDatabaseURL = "postgresql://product_reader:reader-password@127.0.0.1:5432/product"

func TestLoad_Defaults(t *testing.T) {
	// given
	values := map[string]string{databaseURLSetting: testDatabaseURL}

	// when
	settings, err := load(mapLookup(values))
	// then
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	if settings.ServiceName != "product-service" ||
		settings.HTTPAddress.String() != "127.0.0.1:8080" ||
		settings.GRPCAddress.String() != "127.0.0.1:9090" ||
		settings.HealthAddress.String() != "127.0.0.1:8081" {
		t.Errorf("unexpected identity or listener defaults: %#v", settings)
	}
	if settings.Database.URL.Value() != testDatabaseURL ||
		settings.Database.MaxConnections != 8 ||
		settings.Database.ConnectTimeout != 3*time.Second ||
		settings.Database.AcquireTimeout != 2*time.Second ||
		settings.Database.QueryTimeout != 5*time.Second {
		t.Errorf("unexpected database defaults: %#v", settings.Database)
	}
	if settings.StartupTimeout != 10*time.Second ||
		settings.RequestTimeout != 8*time.Second ||
		settings.ProbeTimeout != 2*time.Second ||
		settings.ShutdownTimeout != 10*time.Second {
		t.Errorf("unexpected operation defaults: %#v", settings)
	}
	if settings.HTTPServer != (HTTPServer{
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}) {
		t.Errorf("unexpected HTTP defaults: %#v", settings.HTTPServer)
	}
	if settings.HTTPMaxHeaderBytes != kitconfig.DefaultHTTPMaxHeaderBytes ||
		settings.HTTPMaxBodyBytes != kitconfig.DefaultHTTPMaxBodyBytes {
		t.Errorf(
			"unexpected HTTP size defaults: header=%d body=%d",
			settings.HTTPMaxHeaderBytes,
			settings.HTTPMaxBodyBytes,
		)
	}
	if settings.GRPC != (GRPC{MaxReceiveBytes: 1048576, MaxSendBytes: 8388608}) {
		t.Errorf("unexpected gRPC defaults: %#v", settings.GRPC)
	}
	if settings.Enabled || settings.ExporterEndpoint != nil ||
		settings.ExporterTimeout != 2*time.Second {
		t.Errorf("unexpected telemetry defaults: %#v", settings.Telemetry)
	}
	identity := settings.Identity
	if identity.ServiceNamespace != "insurance-hub" ||
		identity.ServiceName != "product-service" ||
		identity.ServiceVersion != "development" ||
		identity.Environment != "development" ||
		identity.Implementation != "go" ||
		!strings.HasPrefix(identity.ServiceInstance, "local-") {
		t.Errorf("unexpected disabled identity: %#v", identity)
	}
}

func TestLoad_AcceptsTypedOverrides(t *testing.T) {
	// given
	values := map[string]string{
		kitconfig.EnvServiceName:              "product-service",
		kitconfig.EnvHTTPAddress:              "[::1]:8081",
		kitconfig.EnvGRPCAddress:              "[::1]:9090",
		kitconfig.EnvHealthAddress:            "[::1]:8080",
		databaseURLSetting:                    "postgres://reader:secret@db.internal:5433/catalog?sslmode=require",
		databaseMaxConnsSetting:               "16",
		databaseConnectSetting:                "4s",
		databaseAcquireSetting:                "3s",
		databaseQuerySetting:                  "6s",
		startupTimeoutSetting:                 "12s",
		kitconfig.EnvRequestTimeout:           "9s",
		kitconfig.EnvProbeTimeout:             "3s",
		kitconfig.EnvHTTPReadHeaderTimeout:    "6s",
		kitconfig.EnvHTTPReadTimeout:          "12s",
		kitconfig.EnvHTTPWriteTimeout:         "12s",
		kitconfig.EnvHTTPIdleTimeout:          "45s",
		kitconfig.EnvHTTPMaxHeaderBytes:       "32768",
		kitconfig.EnvHTTPMaxBodyBytes:         "8192",
		kitconfig.EnvGRPCMaxReceiveBytes:      "2097152",
		kitconfig.EnvGRPCMaxSendBytes:         "16777216",
		kitconfig.EnvShutdownTimeout:          "12s",
		kitconfig.EnvLogLevel:                 "debug",
		kitconfig.EnvOTELEnabled:              "true",
		kitconfig.EnvOTELExporterOTLPEndpoint: "https://collector.internal:4317",
		kitconfig.EnvOTELExporterOTLPTimeout:  "2s",
		kitconfig.EnvDeploymentEnvironment:    "test",
		kitconfig.EnvServiceVersion:           "git-6c4669c81d3a",
		kitconfig.EnvServiceInstanceID:        "test-instance",
	}

	// when
	settings, err := load(mapLookup(values))
	// then
	if err != nil {
		t.Fatalf("load overrides: %v", err)
	}
	if settings.ServiceName != "product-service" ||
		settings.HTTPAddress.String() != "[::1]:8081" ||
		settings.GRPCAddress.String() != "[::1]:9090" ||
		settings.HealthAddress.String() != "[::1]:8080" {
		t.Errorf("unexpected identity or listener overrides: %#v", settings)
	}
	if settings.Database.MaxConnections != 16 ||
		settings.Database.ConnectTimeout != 4*time.Second ||
		settings.Database.AcquireTimeout != 3*time.Second ||
		settings.Database.QueryTimeout != 6*time.Second {
		t.Errorf("unexpected database overrides: %#v", settings.Database)
	}
	if settings.StartupTimeout != 12*time.Second ||
		settings.RequestTimeout != 9*time.Second ||
		settings.ProbeTimeout != 3*time.Second ||
		settings.ShutdownTimeout != 12*time.Second {
		t.Errorf("unexpected operation overrides: %#v", settings)
	}
	if settings.ReadHeaderTimeout != 6*time.Second ||
		settings.ReadTimeout != 12*time.Second ||
		settings.WriteTimeout != 12*time.Second ||
		settings.IdleTimeout != 45*time.Second {
		t.Errorf("unexpected HTTP overrides: %#v", settings.HTTPServer)
	}
	if settings.HTTPMaxHeaderBytes != 32768 || settings.HTTPMaxBodyBytes != 8192 {
		t.Errorf(
			"unexpected HTTP size overrides: header=%d body=%d",
			settings.HTTPMaxHeaderBytes,
			settings.HTTPMaxBodyBytes,
		)
	}
	if settings.MaxReceiveBytes != 2097152 || settings.MaxSendBytes != 16777216 {
		t.Errorf("unexpected gRPC overrides: %#v", settings.GRPC)
	}
	if !settings.Enabled ||
		settings.ExporterEndpoint.String() != "https://collector.internal:4317" ||
		settings.ExporterTimeout != 2*time.Second {
		t.Errorf("unexpected telemetry overrides: %#v", settings.Telemetry)
	}
	if identity := settings.Identity; identity.ServiceNamespace != "insurance-hub" ||
		identity.ServiceName != "product-service" || identity.ServiceVersion != "git-6c4669c81d3a" ||
		identity.Environment != "test" || identity.Implementation != "go" ||
		identity.ServiceInstance != "test-instance" {
		t.Errorf("unexpected test telemetry identity: %#v", identity)
	}
}

func TestLoad_RejectsAbsentEmptyOrBlankDatabaseURL(t *testing.T) {
	// given
	testCases := []struct {
		name   string
		values map[string]string
	}{
		{name: "absent"},
		{name: "empty", values: map[string]string{databaseURLSetting: ""}},
		{name: "blank", values: map[string]string{databaseURLSetting: " 	 "}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			// when
			_, err := load(mapLookup(testCase.values))

			// then
			assertSettingError(t, err, databaseURLSetting)
		})
	}
}

func TestLoad_RejectsDatabaseURLWithoutExplicitUser(t *testing.T) {
	// given
	testCases := []struct {
		name string
		url  string
	}{
		{name: "missing user", url: "postgresql://127.0.0.1:5432/product"},
		{name: "empty user", url: "postgresql://@127.0.0.1:5432/product"},
		{name: "blank user", url: "postgresql://%20@127.0.0.1:5432/product"},
		{
			name: "query user overrides explicit user",
			url:  "postgresql://product_reader@127.0.0.1:5432/product?user=",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			// when
			_, err := load(
				mapLookup(map[string]string{databaseURLSetting: testCase.url}),
			)

			// then
			assertSettingError(t, err, databaseURLSetting)
		})
	}
}

func TestLoad_RejectsDatabaseURLWithInvalidHostSyntax(t *testing.T) {
	const privateMarker = "private-password-marker"
	_, err := load(mapLookup(map[string]string{
		databaseURLSetting: "postgresql://product_reader:" + privateMarker +
			"@bad_host:5432/product",
	}))
	assertSettingError(t, err, databaseURLSetting)
	if strings.Contains(err.Error(), privateMarker) {
		t.Errorf("database URL error exposed credential: %v", err)
	}
}

func TestLoad_RejectsInvalidSettings(t *testing.T) {
	// given
	testCases := []struct {
		name    string
		setting string
		value   string
	}{
		{name: "empty service name", setting: kitconfig.EnvServiceName, value: ""},
		{name: "blank service name", setting: kitconfig.EnvServiceName, value: "   "},
		{
			name:    "malformed HTTP address",
			setting: kitconfig.EnvHTTPAddress,
			value:   "localhost",
		},
		{
			name:    "malformed gRPC address",
			setting: kitconfig.EnvGRPCAddress,
			value:   "localhost:port",
		},
		{
			name:    "malformed management address",
			setting: kitconfig.EnvHealthAddress,
			value:   ":8080",
		},
		{
			name:    "invalid database URL",
			setting: databaseURLSetting,
			value:   "mysql://db/catalog",
		},
		{name: "zero pool maximum", setting: databaseMaxConnsSetting, value: "0"},
		{name: "excessive pool maximum", setting: databaseMaxConnsSetting, value: "33"},
		{name: "noninteger pool maximum", setting: databaseMaxConnsSetting, value: "8.5"},
		{name: "zero connect timeout", setting: databaseConnectSetting, value: "0s"},
		{name: "negative acquire timeout", setting: databaseAcquireSetting, value: "-1s"},
		{name: "malformed query timeout", setting: databaseQuerySetting, value: "soon"},
		{name: "zero startup timeout", setting: startupTimeoutSetting, value: "0"},
		{name: "zero request timeout", setting: kitconfig.EnvRequestTimeout, value: "0s"},
		{name: "zero probe timeout", setting: kitconfig.EnvProbeTimeout, value: "-1ns"},
		{
			name:    "zero header timeout",
			setting: kitconfig.EnvHTTPReadHeaderTimeout,
			value:   "0s",
		},
		{name: "zero read timeout", setting: kitconfig.EnvHTTPReadTimeout, value: "0s"},
		{name: "zero write timeout", setting: kitconfig.EnvHTTPWriteTimeout, value: "0s"},
		{name: "zero idle timeout", setting: kitconfig.EnvHTTPIdleTimeout, value: "0s"},
		{
			name:    "undersized header maximum",
			setting: kitconfig.EnvHTTPMaxHeaderBytes,
			value:   "1023",
		},
		{
			name:    "oversized body maximum",
			setting: kitconfig.EnvHTTPMaxBodyBytes,
			value:   "1048577",
		},
		{
			name:    "zero receive maximum",
			setting: kitconfig.EnvGRPCMaxReceiveBytes,
			value:   "0",
		},
		{
			name:    "excessive receive maximum",
			setting: kitconfig.EnvGRPCMaxReceiveBytes,
			value:   "16777217",
		},
		{name: "zero send maximum", setting: kitconfig.EnvGRPCMaxSendBytes, value: "0"},
		{
			name:    "excessive send maximum",
			setting: kitconfig.EnvGRPCMaxSendBytes,
			value:   "67108865",
		},
		{name: "zero shutdown timeout", setting: kitconfig.EnvShutdownTimeout, value: "0s"},
		{name: "unsupported log level", setting: kitconfig.EnvLogLevel, value: "verbose"},
		{
			name:    "malformed telemetry switch",
			setting: kitconfig.EnvOTELEnabled,
			value:   "sometimes",
		},
		{
			name:    "zero exporter timeout",
			setting: kitconfig.EnvOTELExporterOTLPTimeout,
			value:   "0s",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			values := map[string]string{
				databaseURLSetting: testDatabaseURL,
				testCase.setting:   testCase.value,
			}

			// when
			_, err := load(mapLookup(values))

			// then
			assertSettingError(t, err, testCase.setting)
		})
	}
}

func TestLoad_RejectsDuplicateListenerAddresses(t *testing.T) {
	// given
	testCases := []struct {
		name    string
		setting string
		value   string
	}{
		{
			name:    "gRPC duplicates HTTP",
			setting: kitconfig.EnvGRPCAddress,
			value:   "127.0.0.1:8080",
		},
		{
			name:    "management duplicates HTTP",
			setting: kitconfig.EnvHealthAddress,
			value:   "127.0.0.1:8080",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			values := map[string]string{
				databaseURLSetting: testDatabaseURL,
				testCase.setting:   testCase.value,
			}

			// when
			_, err := load(mapLookup(values))

			// then
			assertSettingError(t, err, testCase.setting)
		})
	}
}

func TestLoad_RejectsInvalidTimeoutRelationships(t *testing.T) {
	// given
	testCases := []struct {
		name    string
		setting string
		values  map[string]string
	}{
		{
			name:    "connect exceeds startup",
			setting: databaseConnectSetting,
			values:  map[string]string{databaseConnectSetting: "11s"},
		},
		{
			name:    "acquire exceeds query",
			setting: databaseAcquireSetting,
			values:  map[string]string{databaseAcquireSetting: "6s"},
		},
		{
			name:    "query exceeds request",
			setting: databaseQuerySetting,
			values:  map[string]string{databaseQuerySetting: "9s"},
		},
		{
			name:    "probe exceeds query",
			setting: kitconfig.EnvProbeTimeout,
			values:  map[string]string{kitconfig.EnvProbeTimeout: "6s"},
		},
		{
			name:    "header exceeds read",
			setting: kitconfig.EnvHTTPReadHeaderTimeout,
			values:  map[string]string{kitconfig.EnvHTTPReadHeaderTimeout: "11s"},
		},
		{
			name:    "read exceeds write",
			setting: kitconfig.EnvHTTPReadTimeout,
			values:  map[string]string{kitconfig.EnvHTTPReadTimeout: "11s"},
		},
		{
			name:    "request reaches write",
			setting: kitconfig.EnvRequestTimeout,
			values:  map[string]string{kitconfig.EnvRequestTimeout: "10s"},
		},
		{
			name:    "shutdown below request plus exporter",
			setting: kitconfig.EnvShutdownTimeout,
			values:  map[string]string{kitconfig.EnvShutdownTimeout: "9s"},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			testCase.values[databaseURLSetting] = testDatabaseURL

			// when
			_, err := load(mapLookup(testCase.values))

			// then
			if setting, _ := kitconfig.ErrorDetails(err); setting != testCase.setting {
				t.Fatalf("error = %v, want setting %s", err, testCase.setting)
			}
		})
	}
}

func TestLoad_SharedTimeoutBudgets(t *testing.T) {
	deployed := map[string]string{
		databaseURLSetting:                   testDatabaseURL,
		kitconfig.EnvRequestTimeout:          "8s",
		kitconfig.EnvOTELExporterOTLPTimeout: "2s",
		kitconfig.EnvShutdownTimeout:         "10s",
		kitconfig.EnvHTTPReadTimeout:         "10s",
		kitconfig.EnvHTTPWriteTimeout:        "10s",
	}

	t.Run("deployed values load", func(t *testing.T) {
		// when
		got, err := load(mapLookup(deployed))
		// then
		if err != nil {
			t.Fatalf("load deployed timeouts: %v", err)
		}
		if got.RequestTimeout != 8*time.Second || got.ExporterTimeout != 2*time.Second ||
			got.ShutdownTimeout != 10*time.Second || got.ReadTimeout != 10*time.Second ||
			got.WriteTimeout != 10*time.Second {
			t.Errorf("unexpected timeouts: %+v", got)
		}
	})

	for _, test := range []struct {
		name, setting, value, wantSetting, wantReason string
	}{
		{
			"shutdown does not cover request plus exporter",
			kitconfig.EnvShutdownTimeout, "9s",
			kitconfig.EnvShutdownTimeout,
			"must cover REQUEST_TIMEOUT plus OTEL_EXPORTER_OTLP_TIMEOUT",
		},
		{
			"request equals write",
			kitconfig.EnvRequestTimeout, "10s",
			kitconfig.EnvRequestTimeout,
			"must be less than HTTP_WRITE_TIMEOUT",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			values := mapLookupValues(deployed)
			values[test.setting] = test.value

			// when
			_, err := load(mapLookup(values))

			// then
			setting, reason := kitconfig.ErrorDetails(err)
			if setting != test.wantSetting || reason != test.wantReason {
				t.Errorf("safe details = (%q, %q)", setting, reason)
			}
		})
	}
}

func TestLoad_AllowsDisabledTelemetryWithoutEndpoint(t *testing.T) {
	// given
	values := map[string]string{
		databaseURLSetting:       testDatabaseURL,
		kitconfig.EnvOTELEnabled: "false",
	}

	// when
	settings, err := load(mapLookup(values))
	// then
	if err != nil {
		t.Fatalf("load with disabled telemetry: %v", err)
	}
	if settings.ExporterEndpoint != nil {
		t.Errorf(
			"disabled exporter endpoint = %v, want nil",
			settings.ExporterEndpoint,
		)
	}
}

func TestLoad_RequiresEndpointForEnabledTelemetry(t *testing.T) {
	// given
	values := map[string]string{
		databaseURLSetting:       testDatabaseURL,
		kitconfig.EnvOTELEnabled: "true",
	}

	// when
	_, err := load(mapLookup(values))

	// then
	assertSettingError(t, err, kitconfig.EnvOTELExporterOTLPEndpoint)
}

func TestLoad_AcceptsExplicitQAAndTestIdentity(t *testing.T) {
	// given
	qaValues := map[string]string{
		databaseURLSetting:                    testDatabaseURL,
		kitconfig.EnvOTELEnabled:              "true",
		kitconfig.EnvOTELExporterOTLPEndpoint: "http://collector.internal:4317",
		kitconfig.EnvDeploymentEnvironment:    "qa",
		kitconfig.EnvServiceVersion:           "git-6c4669c81d3a",
		kitconfig.EnvServiceInstanceID:        "123e4567-e89b-42d3-a456-426614174000",
	}
	testValues := map[string]string{
		databaseURLSetting:                    testDatabaseURL,
		kitconfig.EnvOTELEnabled:              "true",
		kitconfig.EnvOTELExporterOTLPEndpoint: "http://127.0.0.1:4317",
		kitconfig.EnvDeploymentEnvironment:    "test",
		kitconfig.EnvServiceVersion:           "git-6c4669c81d3a",
		kitconfig.EnvServiceInstanceID:        "test-instance",
	}

	// when
	qa, qaErr := load(mapLookup(qaValues))
	testSettings, testErr := load(mapLookup(testValues))

	// then
	if qaErr != nil || testErr != nil {
		t.Fatalf("load identities: qa=%v test=%v", qaErr, testErr)
	}
	if qa.Identity.ServiceInstance != qaValues[kitconfig.EnvServiceInstanceID] ||
		qa.Identity.Environment != "qa" ||
		qa.Identity.ServiceVersion != qaValues[kitconfig.EnvServiceVersion] {
		t.Errorf("unexpected QA identity: %#v", qa.Identity)
	}
	if testSettings.Identity.ServiceInstance != "test-instance" ||
		testSettings.Identity.Environment != "test" ||
		testSettings.Identity.ServiceVersion != "git-6c4669c81d3a" {
		t.Errorf("unexpected test identity: %#v", testSettings.Identity)
	}
}

func TestLoad_ReleaseEnvironmentsUseProductIdentityPolicy(t *testing.T) {
	// given
	base := map[string]string{
		databaseURLSetting:                    testDatabaseURL,
		kitconfig.EnvOTELEnabled:              "true",
		kitconfig.EnvOTELExporterOTLPEndpoint: "http://collector.internal:4317",
		kitconfig.EnvServiceVersion:           "git-6c4669c81d3a",
		kitconfig.EnvServiceInstanceID:        "123e4567-e89b-42d3-a456-426614174000",
	}
	for _, environment := range []string{"staging", "preprod", "preview-42"} {
		t.Run(environment, func(t *testing.T) {
			values := mapLookupValues(base)
			values[kitconfig.EnvDeploymentEnvironment] = environment
			// when
			settings, err := load(mapLookup(values))
			// then
			if err != nil || settings.Identity.Environment != environment {
				t.Errorf(
					"release environment %q: settings=%+v err=%v",
					environment,
					settings.Identity,
					err,
				)
			}
		})
	}
	for _, scenario := range []struct {
		name, setting, value, want string
	}{
		{"malformed environment", kitconfig.EnvDeploymentEnvironment, "preview/42", kitconfig.EnvDeploymentEnvironment},
		{"mutable version", kitconfig.EnvServiceVersion, "latest", kitconfig.EnvServiceVersion},
		{"local instance", kitconfig.EnvServiceInstanceID, "local-123", "telemetry identity"},
		{"wrong enabled service", kitconfig.EnvServiceName, "other-service", kitconfig.EnvServiceName},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			values := mapLookupValues(base)
			values[kitconfig.EnvDeploymentEnvironment] = "preview-42"
			values[scenario.setting] = scenario.value
			// when
			_, err := load(mapLookup(values))
			// then
			assertSettingError(t, err, scenario.want)
			if strings.Contains(err.Error(), scenario.value) {
				t.Error("identity failure disclosed rejected value")
			}
		})
	}
}

func mapLookupValues(values map[string]string) map[string]string {
	copy := make(map[string]string, len(values))
	for key, value := range values {
		copy[key] = value
	}
	return copy
}

func TestLoad_RejectsNonCanonicalSourceVersionsWhenExportIsDisabled(t *testing.T) {
	for _, test := range []struct{ environment, version string }{
		{"qa", "sha-6c4669c81d3a"},
		{"qa", "git-000000000000"},
		{"qa", "git-6C4669C81D3A"},
		{"local-dev", "development"},
	} {
		t.Run(test.environment+"/"+test.version, func(t *testing.T) {
			// when
			_, err := load(mapLookup(map[string]string{
				databaseURLSetting:                 testDatabaseURL,
				kitconfig.EnvDeploymentEnvironment: test.environment,
				kitconfig.EnvServiceVersion:        test.version,
				kitconfig.EnvServiceInstanceID:     "test-instance",
			}))

			// then
			setting, reason := kitconfig.ErrorDetails(err)
			if setting != kitconfig.EnvServiceVersion ||
				reason != canonicalVersionReason {
				t.Errorf("safe details = (%q, %q)", setting, reason)
			}
			if want := "invalid " + kitconfig.EnvServiceVersion + ": " + canonicalVersionReason; err.Error() != want {
				t.Errorf("error = %q, want only the setting and fixed reason", err)
			}
		})
	}
}

func TestLoad_RejectsForeignServiceNameSafely(t *testing.T) {
	// given
	const foreignName = "foreign-service"

	// when
	_, err := load(mapLookup(map[string]string{
		databaseURLSetting:       testDatabaseURL,
		kitconfig.EnvServiceName: foreignName,
	}))

	// then
	setting, reason := kitconfig.ErrorDetails(err)
	if setting != kitconfig.EnvServiceName ||
		reason != "must match the service's fixed logical name" {
		t.Errorf("safe details = (%q, %q)", setting, reason)
	}
	if strings.Contains(err.Error(), foreignName) {
		t.Errorf("error exposes foreign service name: %q", err)
	}
}

func TestLoad_RejectsInvalidEnabledIdentityWithoutEchoingValues(t *testing.T) {
	// given
	const privateMarker = "private-identity-marker\n"
	tests := []struct {
		name    string
		setting string
		value   string
		want    string
	}{
		{name: "missing environment", want: kitconfig.EnvDeploymentEnvironment},
		{
			name:    "mutable QA version",
			setting: kitconfig.EnvServiceVersion,
			value:   "latest",
			want:    kitconfig.EnvServiceVersion,
		},
		{name: "missing QA Pod UID", want: kitconfig.EnvServiceInstanceID},
		{
			name:    "invalid QA instance",
			setting: kitconfig.EnvServiceInstanceID,
			value:   privateMarker,
			want:    kitconfig.EnvServiceInstanceID,
		},
		{
			name:    "wrong logical name",
			setting: kitconfig.EnvServiceName,
			value:   "other-service",
			want:    kitconfig.EnvServiceName,
		},
		{
			name:    "non-contract exporter timeout",
			setting: kitconfig.EnvOTELExporterOTLPTimeout,
			value:   "3s",
			want:    kitconfig.EnvOTELExporterOTLPTimeout,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// given
			values := map[string]string{
				databaseURLSetting:                    testDatabaseURL,
				kitconfig.EnvOTELEnabled:              "true",
				kitconfig.EnvOTELExporterOTLPEndpoint: "http://collector.internal:4317",
				kitconfig.EnvDeploymentEnvironment:    "qa",
				kitconfig.EnvServiceVersion:           "git-6c4669c81d3a",
				kitconfig.EnvServiceInstanceID:        "123e4567-e89b-42d3-a456-426614174000",
			}
			switch test.name {
			case "missing environment":
				delete(values, kitconfig.EnvDeploymentEnvironment)
			case "missing QA Pod UID":
				delete(values, kitconfig.EnvServiceInstanceID)
			default:
				values[test.setting] = test.value
			}

			// when
			_, err := load(mapLookup(values))

			// then
			assertSettingError(t, err, test.want)
			if strings.Contains(err.Error(), privateMarker) {
				t.Errorf("identity error exposes rejected value: %v", err)
			}
		})
	}
}

func TestDatabaseURLAndErrors_RedactCredentialValues(t *testing.T) {
	// given
	const privateMarker = "private-password-marker"
	rawURL := "postgresql://product_reader:" + privateMarker + "@127.0.0.1:5432/product"
	settings, err := load(mapLookup(map[string]string{databaseURLSetting: rawURL}))
	if err != nil {
		t.Fatalf("load database URL: %v", err)
	}

	// when
	formatted := fmt.Sprintf(
		"%s %v %+v %#v",
		settings.Database.URL,
		settings,
		settings,
		settings,
	)
	_, invalidURLError := load(mapLookup(map[string]string{
		databaseURLSetting: "postgresql://product_reader:" + privateMarker + "@bad host/product",
	}))

	// then
	if settings.Database.URL.Value() != rawURL {
		t.Errorf("database URL value = %q, want exact input", settings.Database.URL.Value())
	}
	if strings.Contains(formatted, privateMarker) {
		t.Errorf("formatted settings expose database credential: %s", formatted)
	}
	assertSettingError(t, invalidURLError, databaseURLSetting)
	if strings.Contains(invalidURLError.Error(), privateMarker) {
		t.Errorf("configuration error exposed database credential: %v", invalidURLError)
	}
}

func TestLoad_RejectsInvalidTelemetryEndpointWithoutValue(t *testing.T) {
	// given
	const privateMarker = "private-token-marker"
	values := map[string]string{
		databaseURLSetting:                    testDatabaseURL,
		kitconfig.EnvOTELEnabled:              "true",
		kitconfig.EnvOTELExporterOTLPEndpoint: "http://user:" + privateMarker + "@127.0.0.1:4317",
	}

	// when
	_, err := load(mapLookup(values))

	// then
	assertSettingError(t, err, kitconfig.EnvOTELExporterOTLPEndpoint)
	if strings.Contains(err.Error(), privateMarker) {
		t.Errorf("configuration error exposed secret: %v", err)
	}
}

func mapLookup(values map[string]string) lookupEnv {
	return func(key string) (string, bool) {
		value, found := values[key]
		return value, found
	}
}

func assertSettingError(t *testing.T, err error, setting string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), setting) {
		t.Fatalf("error = %v, want safe diagnostic naming %s", err, setting)
	}
}

func TestErrorDetails_UsesOnlyValidatorOwnedFields(t *testing.T) {
	// given
	_, validation := load(
		mapLookup(
			map[string]string{
				databaseURLSetting:          testDatabaseURL,
				kitconfig.EnvRequestTimeout: "0s",
			},
		),
	)
	if validation == nil {
		t.Fatal("invalid duration accepted")
	}
	_, identityValidation := load(mapLookup(map[string]string{
		databaseURLSetting:                    testDatabaseURL,
		kitconfig.EnvOTELEnabled:              "true",
		kitconfig.EnvOTELExporterOTLPEndpoint: "http://collector.internal:4317",
		kitconfig.EnvDeploymentEnvironment:    "Preview/42",
	}))
	if identityValidation == nil {
		t.Fatal("invalid deployment environment accepted")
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
			"wrapped Product identity validation",
			fmt.Errorf("private-wrapper: %w", identityValidation),
			"DEPLOYMENT_ENVIRONMENT",
			"must contain 1 through 128 ASCII letters, digits, dots, underscores or hyphens",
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
