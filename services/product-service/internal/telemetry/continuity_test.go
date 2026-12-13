package telemetry

import (
	"context"
	"net/http"
	"testing"

	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestHTTPPropagation_ContinuesW3COnly(t *testing.T) {
	// given
	provider := enabledProvider(t)
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	const w3cTrace = "11111111111111111111111111111111"
	const w3cSpan = "4444444444444444"
	const b3Trace = "22222222222222222222222222222222"
	const b3Span = "3333333333333333"
	cases := []struct {
		name, traceID, spanID string
		headers               http.Header
	}{
		{"w3c continues", w3cTrace, w3cSpan, http.Header{
			"Traceparent": {"00-" + w3cTrace + "-" + w3cSpan + "-01"},
			"Tracestate":  {"vendor=value"},
		}},
		{"b3 multi starts a new root", "", "", http.Header{
			"X-B3-Traceid": {b3Trace}, "X-B3-Spanid": {b3Span}, "X-B3-Sampled": {"1"},
		}},
		{"b3 single starts a new root", "", "", http.Header{
			"B3": {b3Trace + "-" + b3Span + "-1"},
		}},
		{"w3c wins alongside b3", w3cTrace, w3cSpan, http.Header{
			"Traceparent":  {"00-" + w3cTrace + "-" + w3cSpan + "-01"},
			"X-B3-Traceid": {b3Trace}, "X-B3-Spanid": {b3Span}, "X-B3-Sampled": {"1"},
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// when
			ctx := provider.HTTPPropagator().
				Extract(context.Background(), propagation.HeaderCarrier(test.headers))
			parent := trace.SpanContextFromContext(ctx)
			_, child := provider.TracerProvider().
				Tracer("continuity-test").
				Start(ctx, "server")
			defer child.End()

			// then
			if test.traceID == "" {
				if parent.IsValid() {
					t.Errorf(
						"B3-only request continued trace %s",
						parent.TraceID(),
					)
				}
				if got := child.SpanContext().TraceID().String(); got == b3Trace {
					t.Error("server span joined the B3 trace")
				}
				return
			}
			if parent.TraceID().String() != test.traceID ||
				parent.SpanID().String() != test.spanID || !parent.IsRemote() {
				t.Errorf(
					"W3C parent = %s/%s remote=%t",
					parent.TraceID(),
					parent.SpanID(),
					parent.IsRemote(),
				)
			}
			if child.SpanContext().TraceID() != parent.TraceID() {
				t.Error("server span detached from the W3C trace")
			}
			if baggage.FromContext(ctx).Len() != 0 {
				t.Error("arbitrary baggage was extracted")
			}
		})
	}
}

func TestHTTPPropagation_InjectsW3COnly(t *testing.T) {
	// given
	provider := enabledProvider(t)
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	_, span := provider.TracerProvider().
		Tracer("continuity-test").
		Start(context.Background(), "client")
	defer span.End()
	request, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/products", nil)
	if err != nil {
		t.Fatal(err)
	}

	// when
	provider.HTTPPropagator().
		Inject(trace.ContextWithSpan(request.Context(), span), propagation.HeaderCarrier(request.Header))

	// then
	want := "00-" + span.SpanContext().TraceID().String() + "-" +
		span.SpanContext().SpanID().String() + "-01"
	if got := request.Header.Get("Traceparent"); got != want {
		t.Errorf("W3C traceparent = %q, want %q", got, want)
	}
	for _, header := range []string{"B3", "X-B3-Traceid", "X-B3-Spanid", "X-B3-Sampled", "Baggage"} {
		if got := request.Header.Get(header); got != "" {
			t.Errorf("unexpected %s header %q", header, got)
		}
	}
}

func TestGRPCPropagation_KeepsW3COnly(t *testing.T) {
	// given
	provider := enabledProvider(t)
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	const traceID = "11111111111111111111111111111111"
	const spanID = "2222222222222222"
	b3Headers := propagation.MapCarrier{
		"x-b3-traceid": traceID, "x-b3-spanid": spanID, "x-b3-sampled": "1",
	}
	w3cHeaders := propagation.MapCarrier{
		"traceparent": "00-" + traceID + "-" + spanID + "-01",
	}

	// when
	b3Parent := trace.SpanContextFromContext(provider.GRPCPropagator().Extract(
		context.Background(), b3Headers,
	))
	w3cParent := trace.SpanContextFromContext(provider.GRPCPropagator().Extract(
		context.Background(), w3cHeaders,
	))

	// then
	if b3Parent.IsValid() {
		t.Errorf("gRPC extracted B3 parent: %s", b3Parent.TraceID())
	}
	if w3cParent.TraceID().String() != traceID || w3cParent.SpanID().String() != spanID ||
		!w3cParent.IsSampled() {
		t.Errorf(
			"gRPC W3C parent = %s/%s sampled=%t",
			w3cParent.TraceID(),
			w3cParent.SpanID(),
			w3cParent.IsSampled(),
		)
	}
}
