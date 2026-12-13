package config

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	kitconfig "github.com/igor-baiborodine/insurance-hub/libs/servicekit/config"
	kitidentity "github.com/igor-baiborodine/insurance-hub/libs/servicekit/identity"
)

// DefaultServiceName identifies startup diagnostics until configuration has been validated.
const DefaultServiceName = "product-service"

const (
	databaseURLSetting      = "PRODUCT_DATABASE_URL"
	databaseMaxConnsSetting = "DB_MAX_CONNS"
	databaseConnectSetting  = "DB_CONNECT_TIMEOUT"
	databaseAcquireSetting  = "DB_ACQUIRE_TIMEOUT"
	databaseQuerySetting    = "DB_QUERY_TIMEOUT"
	startupTimeoutSetting   = "STARTUP_TIMEOUT"
)

// Config contains the immutable settings parsed and validated during process startup.
type Config struct {
	kitconfig.Runtime
	ServiceName        string
	HTTPAddress        Address
	GRPCAddress        Address
	HealthAddress      Address
	HTTPMaxHeaderBytes int
	HTTPMaxBodyBytes   int
	Database           Database
	StartupTimeout     time.Duration
	kitconfig.HTTPServer
	kitconfig.GRPC
	kitconfig.Telemetry
}

// Identity adds Product's fixed service name to the shared resource and log fields.
type Identity struct{ kitidentity.Identity }

// DevelopmentIdentity labels startup diagnostics before configuration is validated.
func DevelopmentIdentity(serviceName string) Identity {
	return Identity{Identity: kitidentity.DevelopmentIdentity(serviceName, os.Getpid())}
}

// Address uses the shared TCP address parser and preserves ephemeral ports.
type Address = kitconfig.Address

// Database contains the restricted Product reader connection and pool limits.
type Database struct {
	URL            DatabaseURL
	MaxConnections int32
	ConnectTimeout time.Duration
	AcquireTimeout time.Duration
	QueryTimeout   time.Duration
}

// DatabaseURL prevents the reader credential from being exposed through ordinary formatting.
type DatabaseURL struct {
	value string
}

// Value returns the PostgreSQL URL for the database adapter.
func (databaseURL DatabaseURL) Value() string {
	return databaseURL.value
}

func (DatabaseURL) String() string {
	return "[REDACTED]"
}

func (DatabaseURL) GoString() string {
	return "[REDACTED]"
}

// HTTPServer contains business HTTP server time bounds.
type HTTPServer = kitconfig.HTTPServer

// GRPC contains business gRPC message-size bounds.
type GRPC = kitconfig.GRPC

// Telemetry contains the optional OTLP trace and metric export configuration.
type Telemetry = kitconfig.Telemetry

// Load reads configuration from the process environment.
func Load() (Config, error) {
	return load(os.LookupEnv)
}

type lookupEnv = kitconfig.Lookup

func load(lookup lookupEnv) (Config, error) {
	runtimeDefaults := kitconfig.DefaultRuntime()

	serviceName, err := kitconfig.ValueOrDefault(
		lookup,
		kitconfig.EnvServiceName,
		DefaultServiceName,
	)
	if err != nil {
		return Config{}, err
	}
	if serviceName != DefaultServiceName {
		return Config{}, kitconfig.Invalid(
			kitconfig.EnvServiceName,
			"must match the service's fixed logical name",
		)
	}

	httpAddress, err := kitconfig.LoadAddress(
		lookup,
		kitconfig.EnvHTTPAddress,
		kitconfig.DefaultHTTPAddress,
	)
	if err != nil {
		return Config{}, err
	}
	grpcAddress, err := kitconfig.LoadAddress(
		lookup,
		kitconfig.EnvGRPCAddress,
		kitconfig.DefaultGRPCAddress,
	)
	if err != nil {
		return Config{}, err
	}
	healthAddress, err := kitconfig.LoadAddress(
		lookup,
		kitconfig.EnvHealthAddress,
		kitconfig.DefaultHealthAddress,
	)
	if err != nil {
		return Config{}, err
	}
	if err := validateDistinctAddresses(httpAddress, grpcAddress, healthAddress); err != nil {
		return Config{}, err
	}

	databaseURL, err := loadDatabaseURL(lookup)
	if err != nil {
		return Config{}, err
	}
	databaseMaxConnections, err := kitconfig.LoadBoundedInt(
		lookup,
		databaseMaxConnsSetting,
		"8",
		1,
		32,
	)
	if err != nil {
		return Config{}, err
	}
	databaseConnectTimeout, err := kitconfig.LoadPositiveDuration(
		lookup,
		databaseConnectSetting,
		"3s",
	)
	if err != nil {
		return Config{}, err
	}
	databaseAcquireTimeout, err := kitconfig.LoadPositiveDuration(
		lookup,
		databaseAcquireSetting,
		"2s",
	)
	if err != nil {
		return Config{}, err
	}
	databaseQueryTimeout, err := kitconfig.LoadPositiveDuration(
		lookup,
		databaseQuerySetting,
		"5s",
	)
	if err != nil {
		return Config{}, err
	}
	startupTimeout, err := kitconfig.LoadPositiveDuration(lookup, startupTimeoutSetting, "10s")
	if err != nil {
		return Config{}, err
	}
	requestTimeout, err := kitconfig.LoadPositiveDuration(
		lookup, kitconfig.EnvRequestTimeout, runtimeDefaults.RequestTimeout.String(),
	)
	if err != nil {
		return Config{}, err
	}
	probeTimeout, err := kitconfig.LoadPositiveDuration(
		lookup, kitconfig.EnvProbeTimeout, runtimeDefaults.ProbeTimeout.String(),
	)
	if err != nil {
		return Config{}, err
	}

	httpServer, err := kitconfig.LoadHTTPServer(lookup)
	if err != nil {
		return Config{}, err
	}
	httpMaxHeaderBytes, err := kitconfig.LoadBoundedInt(
		lookup,
		kitconfig.EnvHTTPMaxHeaderBytes,
		strconv.Itoa(kitconfig.DefaultHTTPMaxHeaderBytes),
		1024,
		1048576,
	)
	if err != nil {
		return Config{}, err
	}
	httpMaxBodyBytes, err := kitconfig.LoadBoundedInt(
		lookup,
		kitconfig.EnvHTTPMaxBodyBytes,
		strconv.Itoa(kitconfig.DefaultHTTPMaxBodyBytes),
		1024,
		1048576,
	)
	if err != nil {
		return Config{}, err
	}

	grpc, err := kitconfig.LoadGRPC(lookup)
	if err != nil {
		return Config{}, err
	}

	shutdownTimeout, err := kitconfig.LoadPositiveDuration(
		lookup, kitconfig.EnvShutdownTimeout, runtimeDefaults.ShutdownTimeout.String(),
	)
	if err != nil {
		return Config{}, err
	}
	logLevelValue, err := kitconfig.ValueOrDefault(
		lookup,
		kitconfig.EnvLogLevel,
		runtimeDefaults.LogLevel.String(),
	)
	if err != nil {
		return Config{}, err
	}
	logLevel, err := kitconfig.ParseLogLevel(kitconfig.EnvLogLevel, logLevelValue)
	if err != nil {
		return Config{}, err
	}
	telemetrySettings, err := loadTelemetry(lookup, serviceName)
	if err != nil {
		return Config{}, err
	}

	if err := validateTimeoutRelationships(timeoutRelationships{
		databaseConnect: databaseConnectTimeout,
		databaseAcquire: databaseAcquireTimeout,
		databaseQuery:   databaseQueryTimeout,
		startup:         startupTimeout,
		request:         requestTimeout,
		probe:           probeTimeout,
		httpReadHeader:  httpServer.ReadHeaderTimeout,
		httpRead:        httpServer.ReadTimeout,
		httpWrite:       httpServer.WriteTimeout,
		shutdown:        shutdownTimeout,
		otelExporter:    telemetrySettings.ExporterTimeout,
	}); err != nil {
		return Config{}, err
	}
	if err := kitconfig.ValidateRuntime(kitconfig.Runtime{
		RequestTimeout: requestTimeout, ProbeTimeout: probeTimeout,
		ShutdownTimeout: shutdownTimeout, LogLevel: logLevel,
	}); err != nil {
		return Config{}, err
	}

	return Config{
		ServiceName:        serviceName,
		HTTPAddress:        httpAddress,
		GRPCAddress:        grpcAddress,
		HealthAddress:      healthAddress,
		HTTPMaxHeaderBytes: httpMaxHeaderBytes,
		HTTPMaxBodyBytes:   httpMaxBodyBytes,
		StartupTimeout:     startupTimeout,
		Runtime: kitconfig.Runtime{
			RequestTimeout:  requestTimeout,
			ProbeTimeout:    probeTimeout,
			ShutdownTimeout: shutdownTimeout,
			LogLevel:        logLevel,
		},
		Database: Database{
			URL:            databaseURL,
			MaxConnections: int32(databaseMaxConnections),
			ConnectTimeout: databaseConnectTimeout,
			AcquireTimeout: databaseAcquireTimeout,
			QueryTimeout:   databaseQueryTimeout,
		},
		HTTPServer: httpServer,
		GRPC:       grpc,
		Telemetry:  telemetrySettings,
	}, nil
}

func validateDistinctAddresses(httpAddress, grpcAddress, healthAddress Address) error {
	listeners := []struct {
		name    string
		address Address
	}{
		{kitconfig.EnvHTTPAddress, httpAddress},
		{kitconfig.EnvGRPCAddress, grpcAddress},
		{kitconfig.EnvHealthAddress, healthAddress},
	}
	for left := range listeners {
		for right := left + 1; right < len(listeners); right++ {
			if listeners[left].address.Port() != 0 &&
				listeners[left].address.String() == listeners[right].address.String() {
				return kitconfig.Invalid(
					listeners[right].name,
					"must be distinct from "+listeners[left].name,
				)
			}
		}
	}
	return nil
}

func loadDatabaseURL(lookup lookupEnv) (DatabaseURL, error) {
	value, exists := lookup(databaseURLSetting)
	if !exists || strings.TrimSpace(value) == "" {
		return DatabaseURL{}, kitconfig.Invalid(databaseURLSetting, "is required")
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") ||
		!kitconfig.ValidHost(parsed.Hostname()) || parsed.User == nil ||
		strings.TrimSpace(parsed.User.Username()) == "" || parsed.Fragment != "" ||
		parsed.Path == "" || parsed.Path == "/" {
		return DatabaseURL{}, kitconfig.Invalid(
			databaseURLSetting,
			"must be a PostgreSQL URL",
		)
	}
	if _, overridesUser := parsed.Query()["user"]; overridesUser {
		return DatabaseURL{}, kitconfig.Invalid(
			databaseURLSetting,
			"must be a PostgreSQL URL",
		)
	}
	if port := parsed.Port(); port != "" {
		portNumber, portErr := strconv.ParseUint(port, 10, 16)
		if portErr != nil || portNumber == 0 {
			return DatabaseURL{}, kitconfig.Invalid(
				databaseURLSetting,
				"must be a PostgreSQL URL",
			)
		}
	}
	return DatabaseURL{value: value}, nil
}

func loadTelemetry(lookup lookupEnv, serviceName string) (Telemetry, error) {
	telemetryDefaults := kitconfig.DefaultTelemetry()
	enabledValue, err := kitconfig.ValueOrDefault(
		lookup, kitconfig.EnvOTELEnabled, strconv.FormatBool(telemetryDefaults.Enabled),
	)
	if err != nil {
		return Telemetry{}, err
	}
	enabled, err := kitconfig.ParseBool(kitconfig.EnvOTELEnabled, enabledValue)
	if err != nil {
		return Telemetry{}, err
	}
	timeout, err := kitconfig.LoadPositiveDuration(
		lookup,
		kitconfig.EnvOTELExporterOTLPTimeout,
		telemetryDefaults.ExporterTimeout.String(),
	)
	if err != nil {
		return Telemetry{}, err
	}
	if enabled && timeout != 2*time.Second {
		return Telemetry{}, kitconfig.Invalid(
			kitconfig.EnvOTELExporterOTLPTimeout,
			"must be 2s when telemetry is enabled",
		)
	}
	endpoint, err := kitconfig.OptionalEndpoint(
		lookup,
		kitconfig.EnvOTELExporterOTLPEndpoint,
		enabled,
	)
	if err != nil {
		return Telemetry{}, err
	}
	identity, err := loadIdentity(lookup, serviceName, enabled)
	if err != nil {
		return Telemetry{}, err
	}
	settings := Telemetry{
		Enabled:          enabled,
		ExporterEndpoint: endpoint,
		ExporterTimeout:  timeout,
		Identity:         identity.Identity,
	}
	if err := kitconfig.ValidateTelemetry(settings); err != nil {
		return Telemetry{}, err
	}
	return settings, nil
}

func loadIdentity(lookup lookupEnv, serviceName string, enabled bool) (Identity, error) {
	identity := DevelopmentIdentity(serviceName)
	fields := []struct {
		name  string
		value *string
	}{
		{kitconfig.EnvDeploymentEnvironment, &identity.Environment},
		{kitconfig.EnvServiceVersion, &identity.ServiceVersion},
		{kitconfig.EnvServiceInstanceID, &identity.ServiceInstance},
	}
	for _, field := range fields {
		fallback := *field.value
		if enabled {
			fallback = ""
		}
		value, err := kitconfig.ValueOrDefault(lookup, field.name, fallback)
		if err != nil {
			return Identity{}, err
		}
		*field.value = value
	}
	if err := identity.Validate(enabled); err != nil {
		return Identity{}, err
	}
	return identity, nil
}

// Validate applies the shared deployment identity policy with the fixed service name.
func (identity Identity) Validate(enabled bool) error {
	return kitidentity.Validate(identity.Identity, DefaultServiceName, enabled)
}

type timeoutRelationships struct {
	databaseConnect time.Duration
	databaseAcquire time.Duration
	databaseQuery   time.Duration
	startup         time.Duration
	request         time.Duration
	probe           time.Duration
	httpReadHeader  time.Duration
	httpRead        time.Duration
	httpWrite       time.Duration
	shutdown        time.Duration
	otelExporter    time.Duration
}

func validateTimeoutRelationships(timeouts timeoutRelationships) error {
	for _, relationship := range []struct {
		setting string
		value   time.Duration
		bound   string
		maximum time.Duration
	}{
		{databaseConnectSetting, timeouts.databaseConnect, startupTimeoutSetting, timeouts.startup},
		{databaseAcquireSetting, timeouts.databaseAcquire, databaseQuerySetting, timeouts.databaseQuery},
		{databaseQuerySetting, timeouts.databaseQuery, kitconfig.EnvRequestTimeout, timeouts.request},
		{kitconfig.EnvProbeTimeout, timeouts.probe, databaseQuerySetting, timeouts.databaseQuery},
		{kitconfig.EnvHTTPReadHeaderTimeout, timeouts.httpReadHeader, kitconfig.EnvHTTPReadTimeout, timeouts.httpRead},
		{kitconfig.EnvHTTPReadTimeout, timeouts.httpRead, kitconfig.EnvHTTPWriteTimeout, timeouts.httpWrite},
	} {
		if relationship.value > relationship.maximum {
			return kitconfig.Invalid(
				relationship.setting,
				"must not exceed "+relationship.bound,
			)
		}
	}
	if timeouts.request >= timeouts.httpWrite {
		return kitconfig.Invalid(
			kitconfig.EnvRequestTimeout,
			"must be less than HTTP_WRITE_TIMEOUT",
		)
	}
	if timeouts.shutdown < timeouts.request+timeouts.otelExporter {
		return kitconfig.Invalid(
			kitconfig.EnvShutdownTimeout,
			"must cover REQUEST_TIMEOUT plus OTEL_EXPORTER_OTLP_TIMEOUT",
		)
	}
	return nil
}
