// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.
// pkg/client/tracing_client_test.go

package client

import (
	"context"
	"testing"

	"github.com/Azure/operatortrace/operatortrace-go/pkg/tracecontext"
	tracingtypes "github.com/Azure/operatortrace/operatortrace-go/pkg/types"
	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func initTracer() trace.Tracer {
	exporter, err := stdouttrace.New(stdouttrace.WithPrettyPrint())
	if err != nil {
		panic(err)
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
	)
	otel.SetTracerProvider(tp)

	return tp.Tracer("operatortrace")
}

func init() {
	// Initialize OTEL text map propagator for tests
	otel.SetTextMapPropagator(propagation.TraceContext{})
}

const (
	testTraceIDHex = "1234567890abcdef1234567890abcdef"
	testSpanIDHex  = "abcdef1234567890"
)

func tracingClientOptionsForTest(t *testing.T, tc TracingClient) Options {
	t.Helper()
	impl, ok := tc.(*tracingClient)
	require.True(t, ok, "expected *tracingClient")
	return impl.options
}

func annotateObjectWithTraceIDs(t *testing.T, obj client.Object, opts Options, traceID, spanID string) {
	t.Helper()
	traceParent, err := tracecontext.TraceParentFromIDs(traceID, spanID)
	require.NoError(t, err)
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	persistTraceCarrier(annotations, opts, traceParent, "")
	obj.SetAnnotations(annotations)
}

func traceIDsFromObject(t *testing.T, obj client.Object, opts Options) (string, string) {
	t.Helper()
	stored, ok := extractTraceContextFromAnnotations(obj.GetAnnotations(), opts)
	if !ok || stored.TraceParent == "" {
		return "", ""
	}
	spanContext, err := tracecontext.SpanContextFromTraceData(stored.TraceParent, stored.TraceState)
	require.NoError(t, err)
	return spanContext.TraceID().String(), spanContext.SpanID().String()
}

func TestNewTracingClient(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()
	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	// Check if the client is not nil
	assert.NotNil(t, tracingClient)
}

func TestEmbedTraceIDInRequest(t *testing.T) {
	// Set up the tracingClient
	fakeClient := fake.NewClientBuilder().WithObjects().Build()
	scheme := runtime.NewScheme()
	corev1.AddToScheme(scheme)

	tracingClient := &tracingClient{
		Logger:  logr.Discard(),
		scheme:  scheme,
		Client:  fakeClient,
		options: newOptions(),
	}

	// Mock object with traceID and spanID annotations
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
	}
	annotateObjectWithTraceIDs(t, pod, tracingClient.options, testTraceIDHex, testSpanIDHex)

	// Set up a trace id request
	request := tracingtypes.RequestWithTraceID{
		Request: ctrlreconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      "test-deployment",
				Namespace: "default",
			},
		},
	}

	// Call the function
	err := tracingClient.EmbedTraceIDInRequest(&request, pod)

	// Assert no error
	assert.NoError(t, err)

	// Assert the object has been updated correctly
	assert.Equal(t, testTraceIDHex, request.Parent.TraceID)
	assert.Equal(t, testSpanIDHex, request.Parent.SpanID)
	assert.Equal(t, "test-pod", request.Parent.Name)
}

func TestAutomaticAnnotationManagement(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()
	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)
	opts := tracingClientOptionsForTest(t, tracingClient)

	ctx := context.Background()

	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	spanID := span.SpanContext().SpanID().String()

	// Create a Pod with an annotation
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
	}

	// Save the Pod
	err = tracingClient.Create(ctx, pod)
	assert.NoError(t, err)

	// Retrieve the Pod and check the annotation
	retrievedPod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)
	assert.NoError(t, err)
	savedTraceID, savedSpanID := traceIDsFromObject(t, retrievedPod, opts)
	assert.Equal(t, traceID, savedTraceID)
	assert.NotEqual(t, spanID, savedSpanID)
	assert.Equal(t, len(spanID), len(savedSpanID))
}

func TestPassingTraceIdInNamespacedName(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()
	// Initialize the TracingClient with parent relationship so trace ID is inherited
	tracingClient := NewTracingClientWithOptions(k8sClient, k8sClient, tracer, logger, nil, WithIncomingTraceRelationship(TraceParentRelationshipParent))

	ctx := context.Background()

	// key := client.ObjectKey{Name: "f620f5cad0af940c294f980c5366a6a1;45f359cdc1c8ab06;Configmap;configmap-10;pre-test-pod", Namespace: "default"}
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	request.Parent.TraceID = "f620f5cad0af940c294f980c5366a6a1"
	request.Parent.SpanID = "45f359cdc1c8ab06"
	request.Parent.Kind = "Configmap"
	request.Parent.Name = "configmap-10"

	// Create a spanId since no GET is being called to initialize the span
	_, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()

	assert.Equal(t, "f620f5cad0af940c294f980c5366a6a1", traceID)
	assert.Equal(t, "pre-test-pod", request.Name)
}

func TestChainReactionTracing(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	// Create an initial Pod
	initialPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "initial-pod",
			Namespace: "default",
		},
	}

	ctx := context.Background()

	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	spanID := span.SpanContext().SpanID().String()

	// Save the initial Pod
	err = tracingClient.Create(ctx, initialPod)
	assert.NoError(t, err)

	// Create a new TracingClient to simulate a fresh client
	newK8sClient := fake.NewClientBuilder().WithObjects(initialPod).Build()
	newTracingClient := NewTracingClient(newK8sClient, newK8sClient, tracer, logger)
	newOpts := tracingClientOptionsForTest(t, newTracingClient)

	// Retrieve the initial Pod to get the trace ID
	retrievedInitialPod := &corev1.Pod{}
	err = newTracingClient.Get(ctx, client.ObjectKey{Name: "initial-pod", Namespace: "default"}, retrievedInitialPod)
	assert.NoError(t, err)

	// Extract the trace ID from the retrieved initial pod annotations
	savedtraceID, savedSpanID := traceIDsFromObject(t, retrievedInitialPod, newOpts)
	assert.Equal(t, traceID, savedtraceID)
	assert.NotEqual(t, spanID, savedSpanID)

	t.Run("", func(t *testing.T) {
		patchPod := client.MergeFrom(retrievedInitialPod.DeepCopy())
		retrievedInitialPod.Status.Phase = corev1.PodRunning
		err := newTracingClient.Status().Patch(ctx, retrievedInitialPod, patchPod)
		assert.NoError(t, err)
		assert.Equal(t, retrievedInitialPod.Status.Phase, corev1.PodRunning)
		retrievedPatchedPod := &corev1.Pod{}
		err = newTracingClient.Get(ctx, client.ObjectKey{Name: "initial-pod", Namespace: "default"}, retrievedPatchedPod)
		assert.NoError(t, err)
		traceid, _ := GetConditionMessage("TraceID", retrievedPatchedPod, k8sClient.Scheme())
		assert.Equal(t, savedtraceID, traceid)
		//Annotations will not be patched with Status.Patch
		_, patchedSpanID := traceIDsFromObject(t, retrievedPatchedPod, newOpts)
		assert.Equal(t, savedSpanID, patchedSpanID)
	})
}

func TestUpdateWithTracing(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)
	opts := tracingClientOptionsForTest(t, tracingClient)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	spanID := span.SpanContext().SpanID().String()

	// Create a Pod with an annotation
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
	}

	// Save the Pod
	err = tracingClient.Create(ctx, pod)
	assert.NoError(t, err)

	// Update the Pod
	pod.Labels = map[string]string{"updated": "true"}
	err = tracingClient.Update(ctx, pod)
	assert.NoError(t, err)

	// Retrieve the Pod and check the annotation
	retrievedPod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)
	assert.NoError(t, err)
	savedTraceID, savedSpanID := traceIDsFromObject(t, retrievedPod, opts)
	assert.Equal(t, traceID, savedTraceID)
	assert.Equal(t, "true", retrievedPod.Labels["updated"])
	assert.NotEqual(t, spanID, savedSpanID)
	assert.Equal(t, len(spanID), len(savedSpanID))

	// Test status update with tracing
	t.Run("update status with tracing", func(t *testing.T) {
		pod.Status.Phase = corev1.PodRunning
		err = tracingClient.Status().Update(ctx, retrievedPod)
		assert.NoError(t, err)
		currentTraceID, _ := traceIDsFromObject(t, retrievedPod, opts)
		assert.Equal(t, traceID, currentTraceID)
	})

	// Update without any meaningful changes
	t.Run("update without changes (should skip update)", func(t *testing.T) {
		// Fetch the current resource again to get the latest state
		currentPod := &corev1.Pod{}
		err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, currentPod)
		assert.NoError(t, err)

		// Attempt update without any changes
		err = tracingClient.Update(ctx, currentPod)
		assert.NoError(t, err)

		// Fetch pod again to check if the resourceVersion has changed
		afterUpdatePod := &corev1.Pod{}
		err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, afterUpdatePod)
		assert.NoError(t, err)

		// resourceVersion should not have changed
		assert.Equal(t, currentPod.ResourceVersion, afterUpdatePod.ResourceVersion, "ResourceVersion should not change if update was skipped")
	})

	// Second status update with no real changes, should skip
	t.Run("second status update without changes (should skip)", func(t *testing.T) {
		// Fetch the current resource again
		latestPod := &corev1.Pod{}
		err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, latestPod)
		assert.NoError(t, err)

		// Attempt status update without any changes
		patch := client.MergeFrom(latestPod.DeepCopy())
		err = tracingClient.Status().Patch(ctx, latestPod, patch)
		assert.NoError(t, err)

		// Fetch the Pod again to verify that resourceVersion hasn't incremented
		afterStatusPatchPod := &corev1.Pod{}
		err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, afterStatusPatchPod)
		assert.NoError(t, err)

		assert.Equal(t, latestPod.ResourceVersion, afterStatusPatchPod.ResourceVersion, "ResourceVersion should not change if status patch was skipped")
	})
}

func TestStartSpan(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	_, span := tracingClient.StartSpan(ctx, "test-span")
	defer span.End()

	traceID := span.SpanContext().TraceID().String()
	spanID := span.SpanContext().SpanID().String()

	assert.NotEmpty(t, traceID)
	assert.NotEmpty(t, spanID)
}

func TestPatchWithTracing(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)
	opts := tracingClientOptionsForTest(t, tracingClient)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	spanID := span.SpanContext().SpanID().String()

	// Create a Pod with an annotation
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
	}

	// Save the Pod
	err = tracingClient.Create(ctx, pod)
	assert.NoError(t, err)

	// Patch the Pod
	podPatch := client.MergeFrom(pod.DeepCopy())
	pod.Labels = map[string]string{"updated": "true"}
	err = tracingClient.Patch(ctx, pod, podPatch)
	assert.NoError(t, err)

	// Retrieve the Pod and check the annotation
	retrievedPod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)
	assert.NoError(t, err)
	savedTraceID, savedSpanID := traceIDsFromObject(t, retrievedPod, opts)
	assert.Equal(t, traceID, savedTraceID)
	assert.Equal(t, "true", retrievedPod.Labels["updated"])
	assert.NotEqual(t, spanID, savedSpanID)
	assert.Equal(t, len(spanID), len(savedSpanID))

	t.Run("status create with tracing", func(t *testing.T) {
		err := tracingClient.Status().Create(ctx, retrievedPod, retrievedPod)
		// fakeClient does not support Create for subresoruce Client
		// https://github.com/kubernetes-sigs/controller-runtime/blob/v0.20.3/pkg/client/fake/client.go#L1227
		assert.Error(t, err)
	})
}

func TestPatchWithTracingClientMerge(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)
	opts := tracingClientOptionsForTest(t, tracingClient)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	spanID := span.SpanContext().SpanID().String()

	// Create a Pod with an annotation
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
	}

	// Save the Pod
	err = tracingClient.Create(ctx, pod)
	assert.NoError(t, err)

	// Patch the Pod
	pod.Labels = map[string]string{"updated": "true"}
	pod.SetOwnerReferences([]metav1.OwnerReference{
		{
			APIVersion: "v1",
			Kind:       "Pod",
			Name:       "test-pod",
			UID:        "1234",
		},
	})
	err = tracingClient.Patch(ctx, pod, client.Merge)
	assert.NoError(t, err)

	// Retrieve the Pod and check the annotation
	retrievedPod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)
	assert.NoError(t, err)
	savedTraceID, savedSpanID := traceIDsFromObject(t, retrievedPod, opts)
	assert.Equal(t, traceID, savedTraceID)
	assert.Equal(t, "true", retrievedPod.Labels["updated"])
	assert.Equal(t, "test-pod", retrievedPod.OwnerReferences[0].Name)
	assert.NotEqual(t, spanID, savedSpanID)
	assert.Equal(t, len(spanID), len(savedSpanID))

	t.Run("status create with tracing", func(t *testing.T) {
		err := tracingClient.Status().Create(ctx, retrievedPod, retrievedPod)
		// fakeClient does not support Create for subresoruce Client
		// https://github.com/kubernetes-sigs/controller-runtime/blob/v0.20.3/pkg/client/fake/client.go#L1227
		assert.Error(t, err)
	})
}

func TestEndTrace(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)
	opts := tracingClientOptionsForTest(t, tracingClient)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	spanID := span.SpanContext().SpanID().String()

	// Create a Pod with an annotation
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{
				{
					Type:   corev1.PodScheduled,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	// Save the Pod
	err = tracingClient.Create(ctx, pod)
	assert.NoError(t, err)

	// Patch the Pod
	podPatch := client.MergeFrom(pod.DeepCopy())
	pod.Labels = map[string]string{"updated": "true"}
	err = tracingClient.Patch(ctx, pod, podPatch)
	assert.NoError(t, err)
	err = tracingClient.Status().Update(ctx, pod)
	assert.NoError(t, err)

	// Retrieve the Pod and check the annotation
	retrievedPod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)
	assert.NoError(t, err)
	savedTraceID, savedSpanID := traceIDsFromObject(t, retrievedPod, opts)
	assert.Equal(t, traceID, savedTraceID)
	assert.Equal(t, "true", retrievedPod.Labels["updated"])
	assert.NotEqual(t, spanID, savedSpanID)
	assert.Equal(t, len(spanID), len(savedSpanID))

	// Test EndTrace
	err = tracingClient.EndTrace(ctx, retrievedPod)
	assert.NoError(t, err)
	finalPod := &corev1.Pod{}
	// Get the pod with default kubernetes client to ensure that there is no traceID and spanID
	err = k8sClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, finalPod)
	assert.NoError(t, err)
	finalTraceID, finalSpanID := traceIDsFromObject(t, finalPod, opts)
	assert.Empty(t, finalTraceID)
	assert.Empty(t, finalSpanID)
	assert.Equal(t, 1, len(finalPod.Status.Conditions))
}

func TestEndTraceChangedAnnotation(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)
	opts := tracingClientOptionsForTest(t, tracingClient)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	spanID := span.SpanContext().SpanID().String()

	// Create a Pod with an annotation
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
	}

	// Save the Pod
	err = tracingClient.Create(ctx, pod)
	assert.NoError(t, err)

	// Patch the Pod
	podPatch := client.MergeFrom(pod.DeepCopy())
	pod.Labels = map[string]string{"updated": "true"}
	err = tracingClient.Patch(ctx, pod, podPatch)
	assert.NoError(t, err)

	// Retrieve the Pod and check the annotation
	retrievedPod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)
	assert.NoError(t, err)
	savedTraceID, savedSpanID := traceIDsFromObject(t, retrievedPod, opts)
	assert.Equal(t, traceID, savedTraceID)
	assert.Equal(t, "true", retrievedPod.Labels["updated"])
	assert.NotEqual(t, spanID, savedSpanID)
	assert.Equal(t, len(spanID), len(savedSpanID))

	// Initialize the TracingClient
	tracingClientNew := NewTracingClient(k8sClient, k8sClient, tracer, logger)
	ctxNew := context.Background()
	request = ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctxNew, spanNew, errNew := tracingClientNew.StartTrace(ctxNew, &request, &corev1.Pod{})
	defer spanNew.End()
	assert.NoError(t, errNew)
	traceIDNew := spanNew.SpanContext().TraceID().String()
	retrievedPodClone := retrievedPod.DeepCopy()
	retrievedPodClone.Status.HostIP = "11.12.13.14"
	tracingClientNew.Update(ctxNew, retrievedPodClone)

	// Test EndTrace and ensure that it did not remove the traceID since it was updated by a different client
	err = tracingClient.EndTrace(ctx, retrievedPod)
	assert.NoError(t, err)
	finalPod := &corev1.Pod{}
	// Get the pod with default kubernetes client to ensure that there is no traceID and spanID
	err = k8sClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, finalPod)
	assert.NoError(t, err)
	finalTraceID, finalSpanID := traceIDsFromObject(t, finalPod, opts)
	assert.Equal(t, traceIDNew, finalTraceID)
	assert.NotEmpty(t, finalSpanID)
}

func TestListWithTracing(t *testing.T) {
	// Create a fake Kubernetes client
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}
	k8sClient := fake.NewClientBuilder().WithObjects(pod).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := testr.New(t)

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()
	assert.NoError(t, err)

	// Retrieve the Pod and check the annotation
	retrievedPod := &corev1.PodList{}
	err = tracingClient.List(ctx, retrievedPod)
	assert.NoError(t, err)
	span = trace.SpanFromContext(ctx)
	traceID := span.SpanContext().TraceID().String()
	assert.NotEmpty(t, traceID)

}

func TestDeleteWithTracing(t *testing.T) {
	// Create a fake Kubernetes client
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}
	k8sClient := fake.NewClientBuilder().WithObjects(pod).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()
	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	assert.NotEmpty(t, traceID)

	// Retrieve the Pod and check the annotation
	err = tracingClient.Delete(ctx, pod)
	assert.NoError(t, err)
	span = trace.SpanFromContext(ctx)
	traceID = span.SpanContext().TraceID().String()
	assert.NotEmpty(t, traceID)
}

func TestDeleteAllOfWithTracing(t *testing.T) {
	// Create a fake Kubernetes client
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pre-test-pod",
			Namespace: "default",
		},
	}
	k8sClient := fake.NewClientBuilder().WithObjects(pod).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	// Create a spanId since no GET is being called to initialize the span
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "pre-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()
	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	assert.NotEmpty(t, traceID)

	// Retrieve the Pod and check the annotation
	retrievedPod := &corev1.Pod{}
	err = tracingClient.DeleteAllOf(ctx, retrievedPod)
	assert.NoError(t, err)
	span = trace.SpanFromContext(ctx)
	traceID = span.SpanContext().TraceID().String()
	assert.NotEmpty(t, traceID)

}

func TestGetConditions(t *testing.T) {
	// Create a scheme
	scheme := runtime.NewScheme()
	corev1.AddToScheme(scheme)

	// Create a Pod object with conditions
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{
				{
					Type:   corev1.PodScheduled,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	// Retrieve the conditions using the getConditions function
	conditions, err := getConditionsAsMap(pod, scheme)

	// Assert no error occurred
	assert.NoError(t, err)

	assert.Equal(t, conditions[0]["Type"], corev1.PodConditionType("PodScheduled"))
}

func TestGetConditionMessage(t *testing.T) {
	// Create a scheme
	scheme := runtime.NewScheme()
	corev1.AddToScheme(scheme)

	// Create a Pod object with conditions
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{
				{
					Type:               corev1.PodScheduled,
					Status:             corev1.ConditionTrue,
					Reason:             "PodScheduled",
					Message:            "Pod has been scheduled",
					LastTransitionTime: metav1.Now(),
				},
			},
		},
	}

	// Retrieve the condition message using the getConditionMessage function
	message, err := GetConditionMessage("PodScheduled", pod, scheme)

	// Assert no error occurred
	assert.NoError(t, err)

	// Assert the message is as expected
	expectedMessage := "Pod has been scheduled"
	assert.Equal(t, expectedMessage, message)
}

func TestSetConditionMessage(t *testing.T) {
	// Create a scheme
	scheme := runtime.NewScheme()
	corev1.AddToScheme(scheme)

	// Create a Pod object with conditions
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{
				{
					Type:               corev1.PodScheduled,
					Status:             corev1.ConditionTrue,
					Reason:             "PodScheduled",
					Message:            "Pod has been scheduled",
					LastTransitionTime: metav1.Now(),
				},
			},
		},
	}

	// Set the condition message using the setConditionMessage function
	err := setConditionMessage("PodScheduled", "New message", pod, scheme)

	// Assert no error occurred
	assert.NoError(t, err)

	// Retrieve the updated condition message using the getConditionMessage function
	message, err := GetConditionMessage("PodScheduled", pod, scheme)

	// Assert no error occurred
	assert.NoError(t, err)

	// Assert the message is as expected
	expectedMessage := "New message"
	assert.Equal(t, expectedMessage, message)

	// Test setting a new condition
	err = setConditionMessage("NewCondition", "Initial message", pod, scheme)

	// Assert no error occurred
	assert.NoError(t, err)

	// Retrieve the new condition message using the getConditionMessage function
	message, err = GetConditionMessage("NewCondition", pod, scheme)

	// Assert no error occurred
	assert.NoError(t, err)

	// Assert the message is as expected
	expectedMessage = "Initial message"
	assert.Equal(t, expectedMessage, message)
}

func TestDeleteCondition(t *testing.T) {
	// Create a scheme
	scheme := runtime.NewScheme()
	corev1.AddToScheme(scheme)

	// Create a Pod object with conditions
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{
				{
					Type:               corev1.PodScheduled,
					Status:             corev1.ConditionTrue,
					Reason:             "PodScheduled",
					Message:            "Pod has been scheduled",
					LastTransitionTime: metav1.Now(),
				},
			},
		},
	}

	// Delete the condition using the deleteCondition function
	err := deleteConditionAsMap("PodScheduled", pod, scheme)

	// Assert no error occurred
	assert.NoError(t, err)

	// Retrieve the conditions using the getConditions function
	conditions, err := getConditionsAsMap(pod, scheme)

	// Assert no error occurred
	assert.NoError(t, err)

	// Assert the conditions are as expected
	expectedConditions := []map[string]interface{}(nil)
	assert.Equal(t, expectedConditions, conditions)
}

func TestApplyPatchTypeDetection(t *testing.T) {
	// This test verifies that Apply patches are correctly detected and routed
	// to the applyPatch method. The fake client doesn't support Apply patches,
	// so we verify the code path is taken by checking that trace annotations
	// are added before the patch attempt.

	// Create a fake Kubernetes client with the target object (fake client needs object to exist)
	existingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "apply-test-pod",
			Namespace: "default",
		},
	}
	k8sClient := fake.NewClientBuilder().WithObjects(existingPod).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "apply-test-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	assert.NotEmpty(t, traceID)

	// Get the pod (to have correct metadata)
	pod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "apply-test-pod", Namespace: "default"}, pod)
	assert.NoError(t, err)

	// Apply the Pod using SSA - fake client will return an error but code path is tested
	err = tracingClient.Patch(ctx, pod, client.Apply, client.FieldOwner("test-controller"))
	// The fake client doesn't support Apply patches
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "apply patches are not supported")

	// Verify that the trace annotations were added to the object before the patch attempt
	// This confirms the Apply code path was taken
	_, ok := extractTraceContextFromAnnotations(pod.GetAnnotations(), tracingClientOptionsForTest(t, tracingClient))
	assert.True(t, ok, "trace annotations should be added to object before Apply attempt")
}

func TestApplyPatchDoesNotGetBeforePatch(t *testing.T) {
	// This test verifies that Apply patches do NOT perform the Get + significant update check
	// that regular patches do. We verify this by confirming that trace annotations are added
	// to the object (which happens in the Apply path) even when the underlying patch fails.

	// Create a fake Kubernetes client with the target object
	existingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "existing-pod",
			Namespace: "default",
			Labels:    map[string]string{"original": "label"},
		},
	}
	k8sClient := fake.NewClientBuilder().WithObjects(existingPod).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	_, span := tracingClient.StartSpan(ctx, "test-span")
	ctx = trace.ContextWithSpan(ctx, span)
	defer span.End()

	// Get the existing pod
	pod := &corev1.Pod{}
	err := tracingClient.Get(ctx, client.ObjectKey{Name: "existing-pod", Namespace: "default"}, pod)
	assert.NoError(t, err)

	// Apply - should fail with "apply not supported" from fake client
	// but trace annotations should still be added (confirming Apply code path)
	err = tracingClient.Patch(ctx, pod, client.Apply, client.FieldOwner("test-controller"))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "apply patches are not supported")

	// The key verification: trace annotations were added to the object
	// This proves the Apply code path was taken (which adds annotations before patching)
	_, ok := extractTraceContextFromAnnotations(pod.GetAnnotations(), tracingClientOptionsForTest(t, tracingClient))
	assert.True(t, ok, "trace annotations should be added by Apply code path")
}

func TestStatusApplyPatchTypeDetection(t *testing.T) {
	// This test verifies that Status Apply patches are correctly detected and routed
	// to the applyStatusPatch method.

	// Create a fake Kubernetes client with an existing pod
	existingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "status-apply-pod",
			Namespace: "default",
		},
	}
	k8sClient := fake.NewClientBuilder().WithObjects(existingPod).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "status-apply-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()

	assert.NoError(t, err)
	traceID := span.SpanContext().TraceID().String()
	assert.NotEmpty(t, traceID)

	// Get the pod first
	pod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "status-apply-pod", Namespace: "default"}, pod)
	assert.NoError(t, err)

	// Apply status update using SSA - fake client will return an error
	pod.Status.Phase = corev1.PodRunning
	err = tracingClient.Status().Patch(ctx, pod, client.Apply, client.FieldOwner("test-controller"))
	// The fake client doesn't support Apply patches
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "apply patches are not supported")
}

func TestStatusApplyPatchDoesNotGetBeforePatch(t *testing.T) {
	// This test verifies that Status Apply patches do NOT perform the Get + significant
	// update check that regular status patches do. We verify this by confirming that
	// trace conditions are set on the object before the patch attempt.

	// Create a fake Kubernetes client with the pod
	existingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "existing-pod",
			Namespace: "default",
		},
	}
	k8sClient := fake.NewClientBuilder().WithObjects(existingPod).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	_, span := tracingClient.StartSpan(ctx, "test-span")
	ctx = trace.ContextWithSpan(ctx, span)
	defer span.End()

	traceID := span.SpanContext().TraceID().String()

	// Get the existing pod
	pod := &corev1.Pod{}
	err := tracingClient.Get(ctx, client.ObjectKey{Name: "existing-pod", Namespace: "default"}, pod)
	assert.NoError(t, err)

	// Status Apply - fake client returns "apply not supported"
	pod.Status.Phase = corev1.PodRunning
	err = tracingClient.Status().Patch(ctx, pod, client.Apply, client.FieldOwner("test-controller"))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "apply patches are not supported")

	// The key verification: trace conditions were set on the object
	// This proves the Status Apply code path was taken
	statusTraceID, err := GetConditionMessage("TraceID", pod, k8sClient.Scheme())
	assert.NoError(t, err)
	assert.Equal(t, traceID, statusTraceID)
}

func TestRegularPatchStillDoesSignificantUpdateCheck(t *testing.T) {
	// This test verifies that regular (non-Apply) patches still do the
	// Get + significant update check, ensuring we didn't break existing behavior.

	// Create a fake Kubernetes client
	existingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "existing-pod",
			Namespace: "default",
			Labels:    map[string]string{"existing": "label"},
		},
	}
	k8sClient := fake.NewClientBuilder().WithObjects(existingPod).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()
	request := ClientObjectToRequestWithTraceID(&client.ObjectKey{Name: "existing-pod", Namespace: "default"})
	ctx, span, err := tracingClient.StartTrace(ctx, &request, &corev1.Pod{})
	defer span.End()
	assert.NoError(t, err)

	// Get the pod
	pod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "existing-pod", Namespace: "default"}, pod)
	assert.NoError(t, err)

	// Get resource version before
	rvBefore := pod.ResourceVersion

	// Regular Patch without making any changes - should skip due to no significant changes
	patch := client.MergeFrom(pod.DeepCopy())
	err = tracingClient.Patch(ctx, pod, patch)
	assert.NoError(t, err)

	// Fetch pod again to verify resourceVersion hasn't changed (update was skipped)
	afterPatchPod := &corev1.Pod{}
	err = tracingClient.Get(ctx, client.ObjectKey{Name: "existing-pod", Namespace: "default"}, afterPatchPod)
	assert.NoError(t, err)

	// ResourceVersion should not change if patch was skipped
	assert.Equal(t, rvBefore, afterPatchPod.ResourceVersion, "ResourceVersion should not change if patch was skipped due to no significant changes")
}

func TestStartReconcileSpan(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()

	// Create a request with trace ID information (simulating what the queue would provide)
	req := tracingtypes.RequestWithTraceID{
		Request: ctrlreconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      "test-pod",
				Namespace: "default",
			},
		},
		Parent: tracingtypes.RequestParent{
			TraceID:   testTraceIDHex,
			SpanID:    testSpanIDHex,
			Name:      "parent-deployment",
			Kind:      "Deployment",
			EventKind: "Update",
		},
	}

	// Start the reconcile span
	ctx, span := tracingClient.StartReconcileSpan(ctx, &req)
	defer span.End()

	// Verify the span is valid
	assert.True(t, span.SpanContext().IsValid())
	assert.True(t, span.SpanContext().IsSampled())

	// Verify the trace ID matches the parent (we should be continuing the same trace)
	assert.Equal(t, testTraceIDHex, span.SpanContext().TraceID().String())

	// Verify the span ID is different from the parent (we created a new span)
	assert.NotEqual(t, testSpanIDHex, span.SpanContext().SpanID().String())

	// Verify context has the span
	spanFromCtx := trace.SpanFromContext(ctx)
	assert.Equal(t, span.SpanContext().SpanID(), spanFromCtx.SpanContext().SpanID())
}

func TestStartReconcileSpanWithoutParent(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()

	// Create a request without parent trace info (new trace)
	req := tracingtypes.RequestWithTraceID{
		Request: ctrlreconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      "test-pod",
				Namespace: "default",
			},
		},
	}

	// Start the reconcile span
	ctx, span := tracingClient.StartReconcileSpan(ctx, &req)
	defer span.End()

	// Verify the span is valid (new trace should be started)
	assert.True(t, span.SpanContext().IsValid())
	assert.True(t, span.SpanContext().IsSampled())

	// Verify context has the span
	spanFromCtx := trace.SpanFromContext(ctx)
	assert.Equal(t, span.SpanContext().SpanID(), spanFromCtx.SpanContext().SpanID())
}

func TestStartReconcileSpanWithLinkedSpans(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()

	// Create a request with parent and linked spans
	req := tracingtypes.RequestWithTraceID{
		Request: ctrlreconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      "test-pod",
				Namespace: "default",
			},
		},
		Parent: tracingtypes.RequestParent{
			TraceID:   testTraceIDHex,
			SpanID:    testSpanIDHex,
			Name:      "parent-deployment",
			Kind:      "Deployment",
			EventKind: "Update",
		},
		LinkedSpans: [10]tracingtypes.LinkedSpan{
			{TraceID: "aaaabbbbccccdddd1111222233334444", SpanID: "1111222233334444"},
			{TraceID: "5555666677778888aaaabbbbccccdddd", SpanID: "5555666677778888"},
		},
		LinkedSpanCount: 2,
	}

	// Start the reconcile span
	ctx, span := tracingClient.StartReconcileSpan(ctx, &req)
	defer span.End()

	// Verify the span is valid
	assert.True(t, span.SpanContext().IsValid())

	// The linked spans are part of the span's internal state and are exported
	// We verify the span was created successfully with the request data
	assert.Equal(t, testTraceIDHex, span.SpanContext().TraceID().String())
}

func TestStartReconcileSpanCreatesChildSpans(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().WithObjects(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
		},
	}).Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()

	// Create a request
	req := tracingtypes.RequestWithTraceID{
		Request: ctrlreconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      "test-pod",
				Namespace: "default",
			},
		},
		Parent: tracingtypes.RequestParent{
			TraceID:   testTraceIDHex,
			SpanID:    testSpanIDHex,
			Name:      "parent-deployment",
			Kind:      "Deployment",
			EventKind: "Update",
		},
	}

	// Start the reconcile span
	ctx, reconcileSpan := tracingClient.StartReconcileSpan(ctx, &req)
	defer reconcileSpan.End()

	reconcileTraceID := reconcileSpan.SpanContext().TraceID().String()
	reconcileSpanID := reconcileSpan.SpanContext().SpanID().String()

	// Now use StartSpan to create a child span - this simulates what happens during reconciliation
	ctx, childSpan := tracingClient.StartSpan(ctx, "child-operation")
	defer childSpan.End()

	// Child span should have the same trace ID but different span ID
	assert.Equal(t, reconcileTraceID, childSpan.SpanContext().TraceID().String())
	assert.NotEqual(t, reconcileSpanID, childSpan.SpanContext().SpanID().String())

	// Get operation should also be a child of the reconcile span
	pod := &corev1.Pod{}
	err := tracingClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, pod)
	assert.NoError(t, err)
}

func TestSpanFromContext(t *testing.T) {
	// Create a fake Kubernetes client
	k8sClient := fake.NewClientBuilder().Build()

	// Create a real tracer
	tracer := initTracer()

	// Create a logger
	logger := logr.Discard()

	// Initialize the TracingClient
	tracingClient := NewTracingClient(k8sClient, k8sClient, tracer, logger)

	ctx := context.Background()

	// Create a request
	req := tracingtypes.RequestWithTraceID{
		Request: ctrlreconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      "test-pod",
				Namespace: "default",
			},
		},
		Parent: tracingtypes.RequestParent{
			TraceID:   testTraceIDHex,
			SpanID:    testSpanIDHex,
			Name:      "parent-deployment",
			Kind:      "Deployment",
			EventKind: "Update",
		},
	}

	// Start the reconcile span
	ctx, reconcileSpan := tracingClient.StartReconcileSpan(ctx, &req)
	defer reconcileSpan.End()

	// Use SpanFromContext to extract the span
	extractedSpan := SpanFromContext(ctx)

	// Verify we got the same span back
	assert.Equal(t, reconcileSpan.SpanContext().TraceID(), extractedSpan.SpanContext().TraceID())
	assert.Equal(t, reconcileSpan.SpanContext().SpanID(), extractedSpan.SpanContext().SpanID())

	// Test that we can add events and attributes to the extracted span
	extractedSpan.AddEvent("test-event")
	extractedSpan.SetAttributes() // No-op but verifies the span is usable
}

func TestSpanFromContextWithNoSpan(t *testing.T) {
	// Test with empty context (no span)
	ctx := context.Background()

	// Should return a no-op span, not panic
	span := SpanFromContext(ctx)

	// No-op span should not be valid but should be usable
	assert.False(t, span.SpanContext().IsValid())

	// Should not panic when using the no-op span
	span.AddEvent("test-event")
	span.SetAttributes()
	span.End()
}
