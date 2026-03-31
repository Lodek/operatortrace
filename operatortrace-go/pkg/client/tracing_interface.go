// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.
// pkg/client/tracing_interface.go

package client

import (
	"context"

	tracingtypes "github.com/Azure/operatortrace/operatortrace-go/pkg/types"
	"go.opentelemetry.io/otel/trace"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TracingClient extends client.Client with tracing functionality
type TracingClient interface {
	client.Client
	trace.Tracer

	// StartReconcileSpan creates a span for the entire reconciliation process using trace context
	// from the RequestWithTraceID. This span should wrap the entire reconciliation and be created
	// before any other operations. The returned context contains the span and should be used for
	// all subsequent operations within the reconciliation.
	StartReconcileSpan(ctx context.Context, req *tracingtypes.RequestWithTraceID) (context.Context, trace.Span)

	StartTrace(ctx context.Context, requestWithTraceID *tracingtypes.RequestWithTraceID, obj client.Object, opts ...client.GetOption) (context.Context, trace.Span, error)
	EndTrace(ctx context.Context, obj client.Object, opts ...client.PatchOption) error
	StartSpan(ctx context.Context, operationName string) (context.Context, trace.Span)
	EmbedTraceIDInRequest(requestWithTraceID *tracingtypes.RequestWithTraceID, obj client.Object) error
}

// SpanFromContext extracts the current span from the context.
// This is useful for accessing the reconciliation span to add attributes, events, or record errors.
// Returns a no-op span if no span is present in the context.
func SpanFromContext(ctx context.Context) trace.Span {
	return trace.SpanFromContext(ctx)
}
