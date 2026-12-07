/*
Copyright 2024.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package action

import (
	"context"
	"testing"

	//

	//
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	dynamicFake "k8s.io/client-go/dynamic/fake"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/common"
	"github.com/admitikcore/admitik/internal/evaluator"
	"github.com/admitikcore/admitik/internal/generation"
	"github.com/admitikcore/admitik/internal/informer"
	"github.com/admitikcore/admitik/internal/kubeapply"
	"github.com/admitikcore/admitik/internal/policystore"
	"github.com/admitikcore/admitik/internal/telemetry"
	"github.com/admitikcore/admitik/internal/template"
	"github.com/admitikcore/admitik/internal/template/cel"
	"github.com/admitikcore/admitik/internal/template/gotmpl"
	"github.com/admitikcore/admitik/internal/template/plain"
	"github.com/admitikcore/admitik/internal/template/starlark"
	"github.com/admitikcore/admitik/internal/trigger"
)

// watched is the key the policies are indexed by, as
// {group}/{version}/{resource}/{namespace}/{name}/{labelSelector}
const watched = "/v1/namespaces///"

// generatedConfigMap is a valid object for the templates of these tests
const generatedConfigMap = `
apiVersion: v1
kind: ConfigMap
metadata:
  name: generated
  namespace: default
data:
  key: value
`

func testEngines(t *testing.T) *template.Registry {
	t.Helper()

	celExpression, err := cel.NewExpression()
	if err != nil {
		t.Fatalf("error creating the CEL engine: %v", err)
	}

	return template.NewRegistry(
		celExpression,
		cel.NewPlaceholders(celExpression),
		gotmpl.New(),
		starlark.New(),
		plain.New(),
	)
}

func newTestWriter(t *testing.T) (*kubeapply.Writer, *dynamicFake.FakeDynamicClient) {
	t.Helper()

	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)

	// The scheme stays empty, so the fake client keeps the objects unstructured, like the real one
	scheme := runtime.NewScheme()

	client := dynamicFake.NewSimpleDynamicClientWithCustomListKinds(
		scheme,
		map[schema.GroupVersionResource]string{{Version: "v1", Resource: "configmaps"}: "ConfigMapList"},
	)

	return kubeapply.NewWriter(client, mapper), client
}

func generationPolicy(template string, conditions ...v1alpha1.ConditionT) *v1alpha1.ClusterGenerationPolicy {
	return &v1alpha1.ClusterGenerationPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "make-configmap"},
		Spec: v1alpha1.ClusterGenerationPolicySpec{
			Triggers: v1alpha1.TriggerT{Resources: []v1alpha1.ResourceTriggerT{{
				GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "namespaces"},
			}}},
			Conditions: conditions,
			Objects: []v1alpha1.ObjectT{{
				Definition: v1alpha1.ObjectDefinitionT{Engine: "plain", Template: template},
			}},
		},
	}
}

func newTestGenerate(t *testing.T, policy *v1alpha1.ClusterGenerationPolicy) (*Generate, dynamic.Interface) {
	t.Helper()

	ctx := context.Background()

	store := policystore.NewPolicyStore[*v1alpha1.ClusterGenerationPolicy]()
	store.Store.AddOrUpdateResource(watched, policy)

	engines := testEngines(t)
	writer, client := newTestWriter(t)

	return NewGenerate(GenerateDependencies{
		Policies: store,
		Renderer: generation.NewRenderer(
			evaluator.New(engines, informer.NewPool(&ctx, nil, 0)), engines),
		Writer:   writer,
		Triggers: &trigger.Cache{},
	}), client
}

// singleLine returns the only decision line of a policy, or fails when there is more than one
func singleLine(t *testing.T, lines []telemetry.DecisionLine) telemetry.DecisionLine {
	t.Helper()

	if len(lines) != 1 {
		t.Fatalf("got %d decision lines, expected one", len(lines))
	}

	return lines[0]
}

func watchedObject() map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{"name": "demo"},
	}
}

func TestGenerateWritesTheRenderedObject(t *testing.T) {
	action, _ := newTestGenerate(t, generationPolicy(generatedConfigMap))

	lines := action.generate(context.Background(),
		generationPolicy(generatedConfigMap), "CREATE", watch.Added,
		[]map[string]any{watchedObject()}).lines

	line := singleLine(t, lines)
	if line.Result != telemetry.OutcomeGenerated {
		t.Errorf("got %q as the result, expected %q", line.Result, telemetry.OutcomeGenerated)
	}
	if line.Reason != telemetry.ReasonNone {
		t.Errorf("got %q as the reason, expected %q", line.Reason, telemetry.ReasonNone)
	}
	// The line is about the object that was written, not the one that triggered the policy
	if line.Object.Kind != "ConfigMap" || line.Object.Name != "generated" || line.Object.Namespace != "default" {
		t.Errorf("got %+v as the object, expected the generated ConfigMap", line.Object)
	}
}

func TestProcessWritesNothingWhenTheObjectIsOutOfTheFilters(t *testing.T) {
	policy := generationPolicy(generatedConfigMap)
	policy.Spec.Triggers.Resources[0].Filters = &v1alpha1.FiltersT{
		Metadata: &v1alpha1.MetadataMatchT{MatchLabels: map[string]string{"team": "core"}},
	}

	action, client := newTestGenerate(t, policy)

	// The watch is wider than the filters: the object arrives and has to be left out
	action.Process(context.Background(), watched, watch.Added, watchedObject())

	if written := writtenConfigMaps(t, client); len(written) != 0 {
		t.Errorf("got %d objects written, expected none", len(written))
	}
}

func TestProcessWritesWhenTheObjectPassesTheFilters(t *testing.T) {
	policy := generationPolicy(generatedConfigMap)
	policy.Spec.Triggers.Resources[0].Filters = &v1alpha1.FiltersT{
		Metadata: &v1alpha1.MetadataMatchT{MatchLabels: map[string]string{"team": "core"}},
	}

	action, client := newTestGenerate(t, policy)

	object := watchedObject()
	object["metadata"].(map[string]any)["labels"] = map[string]any{"team": "core"}

	action.Process(context.Background(), watched, watch.Added, object)

	if written := writtenConfigMaps(t, client); len(written) != 1 {
		t.Errorf("got %d objects written, expected one", len(written))
	}
}

// writtenConfigMaps returns the ConfigMaps the action wrote
func writtenConfigMaps(t *testing.T, client dynamic.Interface) []unstructured.Unstructured {
	t.Helper()

	objects, err := client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).
		Namespace("default").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	return objects.Items
}

func TestProcessWritesNothingWhenTheTriggerIsGone(t *testing.T) {
	policy := generationPolicy(generatedConfigMap)

	ctx := context.Background()
	store := policystore.NewPolicyStore[*v1alpha1.ClusterGenerationPolicy]()
	store.Store.AddOrUpdateResource(watched, policy)

	engines := testEngines(t)
	writer, client := newTestWriter(t)

	action := NewGenerate(GenerateDependencies{
		Policies: store,
		Renderer: generation.NewRenderer(
			evaluator.New(engines, informer.NewPool(&ctx, nil, 0)), engines),
		Writer: writer,
	})

	line := singleLine(t, action.generate(ctx, policy, "DELETE", watch.Deleted,
		[]map[string]any{watchedObject()}).lines)

	if line.Result != telemetry.OutcomeSkipped {
		t.Errorf("got %q as the result, expected %q", line.Result, telemetry.OutcomeSkipped)
	}
	if line.Object.Kind != "Namespace" {
		t.Errorf("got %+v, expected the line to be about the deleted object", line.Object)
	}

	// The canary: the object is not written again
	if _, err := client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).
		Namespace("default").Get(ctx, "generated", metav1.GetOptions{}); err == nil {
		t.Errorf("the object was written for a deleted trigger")
	}
}

func TestGenerateWritesNothingWhenTheTriggerIsOnItsWayOut(t *testing.T) {
	policy := generationPolicy(generatedConfigMap)

	ctx := context.Background()
	store := policystore.NewPolicyStore[*v1alpha1.ClusterGenerationPolicy]()
	store.Store.AddOrUpdateResource(watched, policy)

	engines := testEngines(t)
	writer, client := newTestWriter(t)

	action := NewGenerate(GenerateDependencies{
		Policies: store,
		Renderer: generation.NewRenderer(
			evaluator.New(engines, informer.NewPool(&ctx, nil, 0)), engines),
		Writer: writer,
	})

	// A namespace being deleted keeps reporting updates until it is gone
	terminating := watchedObject()
	terminating["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-02T10:00:00Z"

	line := singleLine(t, action.generate(ctx, policy, "UPDATE", watch.Modified,
		[]map[string]any{terminating, watchedObject()}).lines)

	if line.Result != telemetry.OutcomeSkipped {
		t.Errorf("got %q as the result, expected %q", line.Result, telemetry.OutcomeSkipped)
	}
	if _, err := client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).
		Namespace("default").Get(ctx, "generated", metav1.GetOptions{}); err == nil {
		t.Errorf("the object was written for a trigger on its way out")
	}
}

func TestGenerateSkipsAnObjectThatAlreadyExists(t *testing.T) {
	action, _ := newTestGenerate(t, generationPolicy(generatedConfigMap))
	policy := generationPolicy(generatedConfigMap)

	action.generate(context.Background(), policy, "CREATE", watch.Added,
		[]map[string]any{watchedObject()})

	// The second pass finds the object already there and 'overwriteExisting' is disabled
	line := singleLine(t, action.generate(context.Background(), policy, "CREATE", watch.Added,
		[]map[string]any{watchedObject()}).lines)

	if line.Result != telemetry.OutcomeSkipped {
		t.Errorf("got %q as the outcome, expected %q", line.Result, telemetry.OutcomeSkipped)
	}
	if line.Reason != telemetry.ReasonNone {
		t.Errorf("got %q as the reason, expected %q", line.Reason, telemetry.ReasonNone)
	}
}

func TestGenerateSkipsAPolicyWhoseConditionsAreNotMet(t *testing.T) {
	policy := generationPolicy(generatedConfigMap, v1alpha1.ConditionT{
		Name:   "never",
		Engine: "plain",
		Key:    "no",
		Value:  "yes",
	})

	action, _ := newTestGenerate(t, policy)

	line := singleLine(t, action.generate(context.Background(), policy, "CREATE", watch.Added,
		[]map[string]any{watchedObject()}).lines)

	if line.Result != telemetry.OutcomeSkipped {
		t.Errorf("got %q as the result, expected %q", line.Result, telemetry.OutcomeSkipped)
	}
	if line.Reason != telemetry.ReasonConditions {
		t.Errorf("got %q as the reason, expected %q", line.Reason, telemetry.ReasonConditions)
	}
	// Nothing was written, so the line stays about the object that triggered the policy
	if line.Object.Kind != "Namespace" || line.Object.Name != "demo" {
		t.Errorf("got %+v as the object, expected the watched Namespace", line.Object)
	}
}

func TestGenerateFailsWhenTheRenderedObjectIsNotYAML(t *testing.T) {
	policy := generationPolicy("this is not an object")

	action, _ := newTestGenerate(t, policy)

	line := singleLine(t, action.generate(context.Background(), policy, "CREATE", watch.Added,
		[]map[string]any{watchedObject()}).lines)

	if line.Err == nil {
		t.Fatal("expected an error")
	}
	if line.Result != telemetry.OutcomeFailed {
		t.Errorf("got %q as the outcome, expected %q", line.Result, telemetry.OutcomeFailed)
	}
	if line.Reason != telemetry.ReasonTemplate {
		t.Errorf("got %q as the reason, expected %q", line.Reason, telemetry.ReasonTemplate)
	}
}

func TestWatchedResourceLabel(t *testing.T) {
	cases := map[string]string{
		"/v1/namespaces//":                          "v1/namespaces",
		"apps/v1/deployments/default/api":           "apps/v1/deployments",
		"gateway.networking.k8s.io/v1/httproutes//": "gateway.networking.k8s.io/v1/httproutes",
	}

	for watched, expected := range cases {
		if got := watchedResourceLabel(watched); got != expected {
			t.Errorf("got %q for %q, expected %q", got, watched, expected)
		}
	}
}

func TestTriggerIsOnlyNamedWhenItIsAnotherObject(t *testing.T) {
	namespace := common.ObjectRef{APIVersion: "v1", Kind: "Namespace", Name: "team-c"}
	policy := common.ObjectRef{
		APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy", Namespace: "team-c", Name: "default-deny",
	}

	// What generation does: the policy writes something else than what woke it up
	fields := triggerField(telemetry.DecisionLine{Object: policy}, namespace)
	if len(fields) != 2 || fields[0] != telemetry.FieldTrigger || fields[1] != namespace {
		t.Errorf("got %v, expected the trigger", fields)
	}

	// What a cleanup policy will do: it removes the object that woke it up
	if fields := triggerField(telemetry.DecisionLine{Object: namespace}, namespace); fields != nil {
		t.Errorf("got %v, expected no trigger", fields)
	}
}

func TestAFailedWriteNamesTheObjectItTriedToWrite(t *testing.T) {
	// The writer cannot resolve a kind that does not exist, so the policy gets as far as writing
	policy := generationPolicy(`
apiVersion: v1
kind: DoesNotExist
metadata:
  name: ghost
  namespace: default
`)

	action, _ := newTestGenerate(t, policy)

	line := singleLine(t, action.generate(context.Background(), policy, "CREATE", watch.Added,
		[]map[string]any{watchedObject()}).lines)

	if line.Err == nil {
		t.Fatal("expected an error")
	}
	if line.Result != telemetry.OutcomeFailed || line.Reason != telemetry.ReasonApply {
		t.Errorf("got %q/%q, expected failed/apply", line.Result, line.Reason)
	}
	if line.Object.Kind != "DoesNotExist" || line.Object.Name != "ghost" {
		t.Errorf("got %+v, expected the object it tried to write", line.Object)
	}
}
