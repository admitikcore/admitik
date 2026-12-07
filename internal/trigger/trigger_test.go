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

package trigger_test

import (
	"errors"
	"testing"

	//
	admissionregv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/informer"
	"github.com/admitikcore/admitik/internal/trigger"
)

var pods = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

func matchList(values ...string) *v1alpha1.StringMatchT {
	return &v1alpha1.StringMatchT{MatchList: values}
}

func matchRegex(expression string, negative bool) *v1alpha1.StringMatchT {
	return &v1alpha1.StringMatchT{MatchRegex: &v1alpha1.RegexMatchT{
		Expression: expression,
		Negative:   negative,
	}}
}

func TestFilterMatches(t *testing.T) {
	tests := map[string]struct {
		filters     *v1alpha1.FiltersT
		namespace   string
		name        string
		labels      map[string]any
		annotations map[string]any
		expected    bool
	}{
		"without filters everything matches": {
			expected: true,
		},
		"a namespace in the list matches": {
			filters:   &v1alpha1.FiltersT{Namespace: matchList("team-a", "team-b")},
			namespace: "team-b", expected: true,
		},
		"a namespace out of the list does not match": {
			filters:   &v1alpha1.FiltersT{Namespace: matchList("team-a")},
			namespace: "team-b", expected: false,
		},
		"a namespace matching the regex matches": {
			filters:   &v1alpha1.FiltersT{Namespace: matchRegex("^team-", false)},
			namespace: "team-a", expected: true,
		},
		"a negative regex accepts what it does not match": {
			filters:   &v1alpha1.FiltersT{Namespace: matchRegex("^team-", true)},
			namespace: "kube-system", expected: true,
		},
		"a negative regex rejects what it matches": {
			filters:   &v1alpha1.FiltersT{Namespace: matchRegex("^team-", true)},
			namespace: "team-a", expected: false,
		},
		"the list wins over the regex": {
			filters: &v1alpha1.FiltersT{Name: &v1alpha1.StringMatchT{
				MatchList:  []string{"one"},
				MatchRegex: &v1alpha1.RegexMatchT{Expression: "^two$"},
			}},
			name: "two", expected: false,
		},
		"every label has to be present": {
			filters: &v1alpha1.FiltersT{Metadata: &v1alpha1.MetadataMatchT{
				MatchLabels: map[string]string{"team": "core", "tier": "backend"},
			}},
			labels:   map[string]any{"team": "core", "tier": "backend", "extra": "ignored"},
			expected: true,
		},
		"a missing label does not match": {
			filters: &v1alpha1.FiltersT{Metadata: &v1alpha1.MetadataMatchT{
				MatchLabels: map[string]string{"team": "core", "tier": "backend"},
			}},
			labels: map[string]any{"team": "core"}, expected: false,
		},
		"a label with another value does not match": {
			filters: &v1alpha1.FiltersT{Metadata: &v1alpha1.MetadataMatchT{
				MatchLabels: map[string]string{"team": "core"},
			}},
			labels: map[string]any{"team": "other"}, expected: false,
		},
		"an annotation has to be present": {
			filters: &v1alpha1.FiltersT{Metadata: &v1alpha1.MetadataMatchT{
				MatchAnnotations: map[string]string{"claimed": "false"},
			}},
			annotations: map[string]any{"claimed": "true"}, expected: false,
		},
		"namespace, name, labels and annotations have to match together": {
			filters: &v1alpha1.FiltersT{
				Namespace: matchList("team-a"),
				Name:      matchRegex("^web-", false),
				Metadata:  &v1alpha1.MetadataMatchT{MatchLabels: map[string]string{"team": "core"}},
			},
			namespace: "team-a", name: "web-1", labels: map[string]any{"team": "core"},
			expected: true,
		},
		"one of them failing rejects the object": {
			filters: &v1alpha1.FiltersT{
				Namespace: matchList("team-a"),
				Metadata:  &v1alpha1.MetadataMatchT{MatchLabels: map[string]string{"team": "core"}},
			},
			namespace: "team-a", labels: map[string]any{"team": "other"}, expected: false,
		},
		"a cluster scoped object has no namespace to match": {
			filters:   &v1alpha1.FiltersT{Namespace: matchList("team-a")},
			namespace: "", expected: false,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			filter, err := trigger.CompileFilter(test.filters)
			if err != nil {
				t.Fatalf("unexpected error compiling the filters: %v", err)
			}

			got := filter.Matches(test.namespace, test.name, test.labels, test.annotations)
			if got != test.expected {
				t.Errorf("got %v, expected %v", got, test.expected)
			}
		})
	}
}

func TestFilterMatchesObject(t *testing.T) {
	object := map[string]any{
		"metadata": map[string]any{
			"namespace":   "team-a",
			"name":        "web-1",
			"labels":      map[string]any{"team": "core"},
			"annotations": map[string]any{"claimed": "false"},
		},
	}

	filters := &v1alpha1.FiltersT{
		Namespace: matchList("team-a"),
		Name:      matchRegex("^web-", false),
		Metadata: &v1alpha1.MetadataMatchT{
			MatchLabels:      map[string]string{"team": "core"},
			MatchAnnotations: map[string]string{"claimed": "false"},
		},
	}

	filter, err := trigger.CompileFilter(filters)
	if err != nil {
		t.Fatalf("unexpected error compiling the filters: %v", err)
	}

	if !filter.MatchesObject(object) {
		t.Error("the object matches every filter and was rejected")
	}

	if filter.MatchesObject(map[string]any{}) {
		t.Error("an object without metadata was accepted by a filter that requires it")
	}
}

func TestNewFilterRejectsAnInvalidRegex(t *testing.T) {
	filters := &v1alpha1.FiltersT{Name: matchRegex("(", false)}

	if _, err := trigger.CompileFilter(filters); err == nil {
		t.Error("expected an error for an invalid regular expression")
	}
}

func restMapper(t *testing.T) meta.RESTMapper {
	t.Helper()

	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}, {Group: "apps", Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Pod"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	mapper.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)

	return mapper
}

func resource(group, name string, filters *v1alpha1.FiltersT) v1alpha1.ResourceTriggerT {
	return v1alpha1.ResourceTriggerT{
		GroupVersionResource: metav1.GroupVersionResource{Group: group, Version: "v1", Resource: name},
		Filters:              filters,
	}
}

func TestScope(t *testing.T) {
	tests := map[string]struct {
		resource   v1alpha1.ResourceTriggerT
		expected   informer.Scope
		expectsErr bool
	}{
		"without filters the whole resource type is watched": {
			resource: resource("", "pods", nil),
			expected: informer.Scope{GVR: pods},
		},
		"one namespace narrows the watch": {
			resource: resource("", "pods", &v1alpha1.FiltersT{Namespace: matchList("team-a")}),
			expected: informer.Scope{GVR: pods, Namespace: "team-a"},
		},
		"several namespaces keep the whole resource type": {
			resource: resource("", "pods", &v1alpha1.FiltersT{
				Namespace: matchList("team-a", "team-b")}),
			expected: informer.Scope{GVR: pods},
		},
		"a namespace regex keeps the whole resource type": {
			resource: resource("", "pods", &v1alpha1.FiltersT{
				Namespace: matchRegex("^team-", false)}),
			expected: informer.Scope{GVR: pods},
		},
		"one name narrows the watch": {
			resource: resource("", "pods", &v1alpha1.FiltersT{Name: matchList("web-1")}),
			expected: informer.Scope{GVR: pods, Name: "web-1"},
		},
		"labels narrow the watch": {
			resource: resource("apps", "deployments", &v1alpha1.FiltersT{
				Namespace: matchList("team-a"),
				Metadata:  &v1alpha1.MetadataMatchT{MatchLabels: map[string]string{"team": "core", "app": "web"}},
			}),
			expected: informer.Scope{
				GVR:           schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"},
				Namespace:     "team-a",
				LabelSelector: "app=web,team=core",
			},
		},
		"a cluster scoped resource does not take a namespace": {
			resource: resource("", "namespaces", &v1alpha1.FiltersT{Namespace: matchList("team-a")}),
			expected: informer.Scope{GVR: schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}},
		},
		"a resource type the mapper does not know is watched whole": {
			resource:   resource("", "unknown", &v1alpha1.FiltersT{Namespace: matchList("team-a")}),
			expected:   informer.Scope{GVR: schema.GroupVersionResource{Version: "v1", Resource: "unknown"}},
			expectsErr: true,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := trigger.Scope(restMapper(t), test.resource)

			if test.expectsErr && err == nil {
				t.Error("expected an error resolving the scope")
			}
			if !test.expectsErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != test.expected {
				t.Errorf("got %+v, expected %+v", got, test.expected)
			}
		})
	}
}

func TestScopesAreDeduplicated(t *testing.T) {
	resources := []v1alpha1.ResourceTriggerT{
		resource("", "pods", &v1alpha1.FiltersT{Namespace: matchList("team-a")}),
		resource("", "pods", &v1alpha1.FiltersT{Namespace: matchList("team-a")}),
		resource("", "pods", &v1alpha1.FiltersT{Namespace: matchList("team-b")}),
	}

	scopes, err := trigger.Scopes(restMapper(t), resources)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(scopes) != 2 {
		t.Fatalf("got %d scopes, expected 2: %+v", len(scopes), scopes)
	}
	if scopes[0].Namespace != "team-a" || scopes[1].Namespace != "team-b" {
		t.Errorf("got %+v, expected the namespaces team-a and team-b", scopes)
	}
}

func TestScopesKeepWhatCouldBeResolved(t *testing.T) {
	resources := []v1alpha1.ResourceTriggerT{
		resource("", "pods", &v1alpha1.FiltersT{Namespace: matchList("team-a")}),
		resource("", "unknown", nil),
	}

	scopes, err := trigger.Scopes(restMapper(t), resources)
	if err == nil {
		t.Error("expected the error of the resource type that cannot be resolved")
	}
	if len(scopes) != 2 {
		t.Fatalf("got %d scopes, expected both", len(scopes))
	}
	if scopes[0].Namespace != "team-a" {
		t.Errorf("got %+v, expected the resolved scope to keep its namespace", scopes[0])
	}
}

func TestAccepts(t *testing.T) {
	fallback := []admissionregv1.OperationType{admissionregv1.Create, admissionregv1.Update}

	resources := []v1alpha1.ResourceTriggerT{
		{
			GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
			Operations:           []admissionregv1.OperationType{admissionregv1.Create},
			Filters:              &v1alpha1.FiltersT{Namespace: matchList("team-a")},
		},
		{
			GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "configmaps"},
		},
	}

	configmaps := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

	tests := map[string]struct {
		scope     informer.Scope
		operation string
		object    map[string]any
		expected  bool
	}{
		"a declared operation with an object that passes the filters": {
			scope: informer.Scope{GVR: pods}, operation: "CREATE",
			object: podIn("team-a"), expected: true,
		},
		"the filters of the trigger reject the object": {
			scope: informer.Scope{GVR: pods}, operation: "CREATE",
			object: podIn("team-b"), expected: false,
		},
		"an operation out of the declaration does not wake it": {
			scope: informer.Scope{GVR: pods}, operation: "UPDATE",
			object: podIn("team-a"), expected: false,
		},
		"a trigger without operations uses the fallback": {
			scope: informer.Scope{GVR: configmaps}, operation: "UPDATE",
			object: podIn("team-a"), expected: true,
		},
		"the fallback does not include every operation": {
			scope: informer.Scope{GVR: configmaps}, operation: "DELETE",
			object: podIn("team-a"), expected: false,
		},
		"a resource type no trigger declares does not wake the policy": {
			scope:     informer.Scope{GVR: schema.GroupVersionResource{Version: "v1", Resource: "secrets"}},
			operation: "CREATE", object: podIn("team-a"), expected: false,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			compiled, err := trigger.Compile(resources)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := compiled.Accepts(test.scope, test.operation, test.object, fallback); got != test.expected {
				t.Errorf("got %v, expected %v", got, test.expected)
			}
		})
	}
}

func TestAcceptsWithTheCatchAllOperation(t *testing.T) {
	resources := []v1alpha1.ResourceTriggerT{{
		GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
		Operations:           []admissionregv1.OperationType{admissionregv1.OperationAll},
	}}

	compiled, err := trigger.Compile(resources)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The catch-all covers every operation the integration supports
	supported := []admissionregv1.OperationType{
		admissionregv1.Create, admissionregv1.Update, admissionregv1.Delete,
	}

	if !compiled.Accepts(informer.Scope{GVR: pods}, "DELETE", podIn("team-a"), supported) {
		t.Error("the catch-all operation does not wake the policy up")
	}
}

// podIn returns a pod in a namespace, as the informer cache holds it
func podIn(namespace string) map[string]any {
	return map[string]any{"metadata": map[string]any{
		"namespace": namespace,
		"name":      "one",
	}}
}

// BenchmarkFilterMatches measures the predicate the admission server runs on every request
func BenchmarkFilterMatches(b *testing.B) {
	filters := &v1alpha1.FiltersT{
		Namespace: matchRegex("^team-", false),
		Name:      matchRegex("^web-", false),
		Metadata: &v1alpha1.MetadataMatchT{
			MatchLabels: map[string]string{"team": "core", "tier": "backend"},
		},
	}

	filter, err := trigger.CompileFilter(filters)
	if err != nil {
		b.Fatalf("unexpected error: %v", err)
	}

	labels := map[string]any{"team": "core", "tier": "backend", "app": "web"}

	b.ReportAllocs()
	for range b.N {
		filter.Matches("team-a", "web-1", labels, nil)
	}
}

// BenchmarkFilterMatchesByList measures the same predicate when the value is in a list
func BenchmarkFilterMatchesByList(b *testing.B) {
	filters := &v1alpha1.FiltersT{
		Namespace: matchList("team-a", "team-b", "team-c"),
		Name:      matchList("web-1", "web-2", "web-3"),
	}

	filter, err := trigger.CompileFilter(filters)
	if err != nil {
		b.Fatalf("unexpected error: %v", err)
	}

	b.ReportAllocs()
	for range b.N {
		filter.Matches("team-b", "web-2", nil, nil)
	}
}

// BenchmarkCompile measures what a policy with a regex costs when it is compiled
func BenchmarkCompile(b *testing.B) {
	filters := &v1alpha1.FiltersT{
		Namespace: matchRegex("^team-", false),
		Name:      matchRegex("^web-", false),
	}

	b.ReportAllocs()
	for range b.N {
		if _, err := trigger.CompileFilter(filters); err != nil {
			b.Fatalf("unexpected error: %v", err)
		}
	}
}

// BenchmarkAccepts measures the whole gate of the background path: operation and filters
func BenchmarkAccepts(b *testing.B) {
	resources := []v1alpha1.ResourceTriggerT{
		{
			GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
			Operations:           []admissionregv1.OperationType{admissionregv1.Create},
			Filters: &v1alpha1.FiltersT{
				Namespace: matchList("team-a"),
				Metadata:  &v1alpha1.MetadataMatchT{MatchLabels: map[string]string{"team": "core"}},
			},
		},
	}

	object := map[string]any{"metadata": map[string]any{
		"namespace": "team-a",
		"name":      "web-1",
		"labels":    map[string]any{"team": "core"},
	}}

	scope := informer.Scope{GVR: pods}

	compiled, err := trigger.Compile(resources)
	if err != nil {
		b.Fatalf("unexpected error: %v", err)
	}

	b.ReportAllocs()
	for range b.N {
		compiled.Accepts(scope, "CREATE", object, nil)
	}
}

// BenchmarkCacheHit measures the cost of the compiled filters once the policy is cached
func BenchmarkCacheHit(b *testing.B) {
	cache := &trigger.Cache{}
	resources := []v1alpha1.ResourceTriggerT{{
		GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
		Filters: &v1alpha1.FiltersT{
			Namespace: matchRegex("^team-", false),
			Metadata:  &v1alpha1.MetadataMatchT{MatchLabels: map[string]string{"team": "core"}},
		},
	}}

	if _, err := cache.Compile("policy", "1", resources); err != nil {
		b.Fatalf("unexpected error: %v", err)
	}

	b.ReportAllocs()
	for range b.N {
		if _, err := cache.Compile("policy", "1", resources); err != nil {
			b.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestCacheCompilesAgainWhenThePolicyChanges(t *testing.T) {
	cache := &trigger.Cache{}
	resources := []v1alpha1.ResourceTriggerT{{
		GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
		Filters:              &v1alpha1.FiltersT{Namespace: matchList("team-a")},
	}}

	first, err := cache.Compile("policy", "1", resources)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	again, err := cache.Compile("policy", "1", resources)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(first) != 1 || len(again) != 1 || &first[0] != &again[0] {
		t.Error("the same version compiled the filters again")
	}

	updated, err := cache.Compile("policy", "2", resources)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if &first[0] == &updated[0] {
		t.Error("a new version reused the compiled filters")
	}
}

func TestCacheDoesNotKeepABrokenFilter(t *testing.T) {
	cache := &trigger.Cache{}
	resources := []v1alpha1.ResourceTriggerT{{
		GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
		Filters:              &v1alpha1.FiltersT{Name: matchRegex("(", false)},
	}}

	if _, err := cache.Compile("policy", "1", resources); err == nil {
		t.Fatal("expected an error for an invalid regular expression")
	}

	if _, found := cache.Compile("policy", "2", []v1alpha1.ResourceTriggerT{}); found != nil {
		t.Error("the broken filter was cached")
	}
}

func TestCompileRejectsAPlaceholderInATriggerFilter(t *testing.T) {
	// The placeholder would be compared as a literal and never match, so it is an error
	resources := []v1alpha1.ResourceTriggerT{{
		GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
		Filters: &v1alpha1.FiltersT{
			Namespace: matchList("{{cel: object.metadata.namespace }}"),
		},
	}}

	if _, err := trigger.Compile(resources); !errors.Is(err, trigger.ErrPlaceholder) {
		t.Errorf("got %v, expected the placeholder error", err)
	}
}

func TestCompileFilterKeepsAPlaceholderForSources(t *testing.T) {
	// A source filter is resolved against the object before it is compiled
	filters := &v1alpha1.FiltersT{Namespace: matchList("{{cel: object.metadata.namespace }}")}

	if _, err := trigger.CompileFilter(filters); err != nil {
		t.Errorf("a source filter can carry a placeholder: %v", err)
	}
}
