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

package generation_test

import (
	"context"
	"strings"
	"testing"

	//
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/evaluator"
	"github.com/admitikcore/admitik/internal/generation"
	"github.com/admitikcore/admitik/internal/informer"
	"github.com/admitikcore/admitik/internal/telemetry"
	"github.com/admitikcore/admitik/internal/template"
	"github.com/admitikcore/admitik/internal/template/cel"
	"github.com/admitikcore/admitik/internal/template/gotmpl"
	"github.com/admitikcore/admitik/internal/template/plain"
	"github.com/admitikcore/admitik/internal/template/starlark"
)

// quota is a valid object for the templates of these tests
const quota = `
apiVersion: v1
kind: ResourceQuota
metadata:
  name: quota
  namespace: demo
`

// limits is a second valid object, written by the same policy
const limits = `
apiVersion: v1
kind: LimitRange
metadata:
  name: limits
  namespace: demo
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

// testRenderer builds a renderer with no sources: every test here renders without them
func testRenderer(t *testing.T) *generation.Renderer {
	t.Helper()

	ctx := context.Background()
	engines := testEngines(t)

	return generation.NewRenderer(evaluator.New(engines, informer.NewPool(&ctx, nil, 0)), engines)
}

func policy(templates ...string) *v1alpha1.ClusterGenerationPolicy {

	objects := make([]v1alpha1.ObjectT, 0, len(templates))
	for _, source := range templates {
		objects = append(objects, v1alpha1.ObjectT{
			Definition: v1alpha1.ObjectDefinitionT{Engine: "plain", Template: source},
		})
	}

	return &v1alpha1.ClusterGenerationPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "namespace-baseline"},
		Spec: v1alpha1.ClusterGenerationPolicySpec{
			WatchedResources: []v1alpha1.ResourceGroupT{{
				GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "namespaces"},
			}},
			Objects: objects,
		},
	}
}

func namespace(name string) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{"name": name},
	}
}

func TestRenderWritesEveryDeclaredObjectInOrder(t *testing.T) {
	renderer := testRenderer(t)

	result := renderer.Render(policy(quota, limits),
		generation.Event{Type: watch.Added, Object: namespace("demo")})

	if result.Err != nil {
		t.Fatalf("unexpected error: %v", result.Err)
	}
	if !result.Passed {
		t.Fatalf("the conditions were met and the result says otherwise")
	}
	if len(result.Objects) != 2 {
		t.Fatalf("got %d objects, expected 2", len(result.Objects))
	}

	for index, expected := range []struct{ kind, name string }{
		{"ResourceQuota", "quota"},
		{"LimitRange", "limits"},
	} {
		object := result.Objects[index]
		if object.Entry != index {
			t.Errorf("got entry %d in position %d", object.Entry, index)
		}
		if object.Reference.Kind != expected.kind || object.Reference.Name != expected.name {
			t.Errorf("got %+v in position %d, expected %s/%s",
				object.Reference, index, expected.kind, expected.name)
		}
		if object.Reference.Namespace != "demo" {
			t.Errorf("got %q as the namespace in position %d, expected demo",
				object.Reference.Namespace, index)
		}
	}
}

func TestRenderStopsAtTheFirstDeclarationItCannotRender(t *testing.T) {
	renderer := testRenderer(t)

	result := renderer.Render(policy(quota, "this is not an object", limits),
		generation.Event{Type: watch.Added, Object: namespace("demo")})

	if result.Err == nil {
		t.Fatal("expected an error")
	}
	if result.Reason != telemetry.ReasonTemplate {
		t.Errorf("got %q as the reason, expected %q", result.Reason, telemetry.ReasonTemplate)
	}
	if !strings.Contains(result.Err.Error(), "objects[1]") {
		t.Errorf("got %q, expected the error to name objects[1]", result.Err)
	}

	// Nothing is written, not even the declaration that did render: the ones after it may read
	// the 'vars' it would have set
	if len(result.Objects) != 0 {
		t.Errorf("got %d objects, expected none", len(result.Objects))
	}
}

func TestRenderSkipsWhenTheConditionsAreNotMet(t *testing.T) {
	renderer := testRenderer(t)
	notMatching := policy(quota)
	notMatching.Spec.Conditions = []v1alpha1.ConditionT{{
		Name: "never", Engine: "plain", Key: "no", Value: "yes",
	}}

	result := renderer.Render(notMatching,
		generation.Event{Type: watch.Added, Object: namespace("demo")})

	if result.Passed {
		t.Errorf("the conditions were not met and the result says otherwise")
	}
	if result.Reason != telemetry.ReasonConditions {
		t.Errorf("got %q as the reason, expected %q", result.Reason, telemetry.ReasonConditions)
	}
	if len(result.Objects) != 0 {
		t.Errorf("got %d objects, expected none", len(result.Objects))
	}
	if result.Err != nil {
		t.Errorf("a policy whose conditions do not match is not an error: %v", result.Err)
	}
}

func TestRenderReportsASourceFailureWithoutStopping(t *testing.T) {
	renderer := testRenderer(t)
	withBrokenSource := policy(quota)
	withBrokenSource.Spec.Sources = []v1alpha1.SourceGroupT{{
		GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "secrets"},
		Filters: &v1alpha1.SourceGroupFiltersT{
			Name: &v1alpha1.SourceGroupFiltersNameT{
				MatchRegex: &v1alpha1.SourceGroupFiltersRegexT{Expression: "("},
			},
		},
	}}

	result := renderer.Render(withBrokenSource,
		generation.Event{Type: watch.Added, Object: namespace("demo")})

	if result.SourcesErr == nil {
		t.Fatal("expected the source failure to be reported")
	}

	// The object is still rendered with the sources that could be read
	if len(result.Objects) != 1 {
		t.Errorf("got %d objects, expected one", len(result.Objects))
	}
}

func TestRenderUsesTheOldObjectOfAnUpdate(t *testing.T) {
	renderer := testRenderer(t)
	cleanup := policy(`
apiVersion: v1
kind: ConfigMap
metadata:
  name: renamed-{{cel: object.metadata.name}}
  namespace: default
`)
	cleanup.Spec.Objects[0].Definition.Engine = "plain+cel"

	result := renderer.Render(cleanup, generation.Event{
		Type:   watch.Modified,
		Object: namespace("new"),
		Old:    namespace("old"),
	})

	if result.Err != nil {
		t.Fatalf("unexpected error: %v", result.Err)
	}
	if len(result.Objects) != 1 {
		t.Fatalf("got %d objects, expected one", len(result.Objects))
	}
	if result.Objects[0].Reference.Name != "renamed-new" {
		t.Errorf("got %q, expected renamed-new", result.Objects[0].Reference.Name)
	}
}

func TestRenderReadsTheDeprecatedSingleObject(t *testing.T) {
	renderer := testRenderer(t)

	deprecated := policy()
	deprecated.Spec.Object = &v1alpha1.ObjectT{
		Definition: v1alpha1.ObjectDefinitionT{Engine: "plain", Template: quota},
	}

	result := renderer.Render(deprecated,
		generation.Event{Type: watch.Added, Object: namespace("demo")})

	if result.Err != nil {
		t.Fatalf("unexpected error: %v", result.Err)
	}
	if len(result.Objects) != 1 {
		t.Fatalf("got %d objects, expected one", len(result.Objects))
	}
	if result.Objects[0].Reference.Name != "quota" {
		t.Errorf("got %q, expected quota", result.Objects[0].Reference.Name)
	}
}
