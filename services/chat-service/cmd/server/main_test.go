package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	kitconfig "github.com/igor-baiborodine/insurance-hub/libs/servicekit/config"

	"github.com/igor-baiborodine/insurance-hub/services/chat-service/internal/config"
)

func TestRunWith_ConfigurationFailureLogsSafely(t *testing.T) {
	// given
	const private = "private-marker"
	cause := kitconfig.Invalid(kitconfig.EnvServiceName, "must match fixed identity")
	load := func() (config.Config, error) { return config.Config{}, cause }
	var output bytes.Buffer

	// when
	err := runWith(
		context.Background(),
		&output,
		load,
		func(context.Context, config.Config, *slog.Logger) error {
			t.Fatal("service started after configuration failure")
			return nil
		},
	)

	// then
	if !errors.Is(err, cause) {
		t.Fatalf("cause lost: %v", err)
	}
	if strings.Contains(output.String(), private) {
		t.Fatalf("unsafe log: %s", output.String())
	}
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &entry); err != nil {
		t.Fatal(err)
	}
	if entry["service_name"] != config.DefaultServiceName ||
		entry["msg"] != "configuration failed" || entry["error"] != "[REDACTED]" {
		t.Errorf("startup log = %#v", entry)
	}
}

func TestRunWith_ServiceFailureIsPreserved(t *testing.T) {
	// given
	cause := errors.New("private-service-cause")
	settings := config.Config{
		ServiceName: config.DefaultServiceName,
		Telemetry: config.Telemetry{
			Identity: config.DevelopmentIdentity(
				config.DefaultServiceName,
			).Identity,
			ExporterTimeout: 1,
		},
	}
	var output bytes.Buffer

	// when
	err := runWith(
		context.Background(),
		&output,
		func() (config.Config, error) { return settings, nil },
		func(context.Context, config.Config, *slog.Logger) error { return cause },
	)

	// then
	if !errors.Is(err, cause) {
		t.Fatalf("cause lost: %v", err)
	}
	if strings.Contains(output.String(), cause.Error()) {
		t.Fatalf("service log disclosed raw error: %s", output.String())
	}
}

func TestRunWith_ServiceFailureLogsValidatedIdentity(t *testing.T) {
	// given
	identity := config.DevelopmentIdentity(config.DefaultServiceName).Identity
	identity.Environment = "qa"
	identity.ServiceVersion = "git-0123456789ab"
	identity.ServiceInstance = "chat-service-0"
	settings := config.Config{
		ServiceName: config.DefaultServiceName,
		Telemetry:   config.Telemetry{Identity: identity},
	}
	cause := errors.New("run service: business HTTP server failed: private-marker")
	var output bytes.Buffer

	// when
	err := runWith(
		context.Background(),
		&output,
		func() (config.Config, error) { return settings, nil },
		func(context.Context, config.Config, *slog.Logger) error { return cause },
	)

	// then
	if !errors.Is(err, cause) {
		t.Fatalf("original service cause lost: %v", err)
	}
	var entry map[string]any
	if decodeErr := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &entry); decodeErr != nil {
		t.Fatalf("decode service log: %v", decodeErr)
	}
	if entry["service_name"] != "chat-service" ||
		entry["service_version"] != "git-0123456789ab" ||
		entry["deployment_environment_name"] != "qa" ||
		entry["service_instance_id"] != "chat-service-0" ||
		entry["level"] != "ERROR" || entry["msg"] != "service failed" ||
		entry["error"] != "[REDACTED]" {
		t.Errorf("unexpected service log: %#v", entry)
	}
}
