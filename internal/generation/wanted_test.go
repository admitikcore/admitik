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
	"errors"
	"testing"

	//
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/common"
	"github.com/admitikcore/admitik/internal/generation"
	"github.com/admitikcore/admitik/internal/informer"
)

var namespacesScope = informer.Scope{
	GVR: schema.GroupVersionResource{Version: "v1", Resource: "namespaces"},
}

// fakeWatches is the cache the policy reads its watched objects from
type fakeWatches struct {
	objects   map[informer.Scope][]map[string]any
	notSynced map[informer.Scope]bool
}

func (f fakeWatches) Snapshot(scope informer.Scope) informer.Snapshot {

	objects := make([]*map[string]any, 0, len(f.objects[scope]))
	for index := range f.objects[scope] {
		objects = append(objects, &f.objects[scope][index])
	}

	return informer.Snapshot{Objects: objects}
}

func (f fakeWatches) ScopeSynced(scope informer.Scope) bool {
	return !f.notSynced[scope]
}

// perNamespace renders one object per watched namespace, with its name in the object name
const perNamespace = `
apiVersion: v1
kind: ResourceQuota
metadata:
  name: quota-{{cel: object.metadata.name}}
  namespace: "{{cel: object.metadata.name}}"
`

func desiredPolicy(templates ...string) *v1alpha1.ClusterGenerationPolicy {

	policy := policy(templates...)
	for index := range policy.Spec.Objects {
		policy.Spec.Objects[index].Definition.Engine = "plain+cel"
	}

	return policy
}

func TestWantedHoldsOneObjectPerWatchedObjectAndDeclaration(t *testing.T) {
	desired := &generation.Desired{
		Renderer: testRenderer(t),
		Watches: fakeWatches{objects: map[informer.Scope][]map[string]any{
			namespacesScope: {namespace("team-a"), namespace("team-b")},
		}},
	}

	wanted, err := desired.For(desiredPolicy(perNamespace, limits))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Two namespaces, two declarations each
	if len(wanted) != 3 {
		t.Fatalf("got %d wanted objects, expected 3: %v", len(wanted), wanted)
	}

	for _, namespace := range []string{"team-a", "team-b"} {
		if !wanted.Contains(quotaOf(namespace)) {
			t.Errorf("the quota of %s is missing from the wanted set", namespace)
		}
	}

	// The second declaration renders the same object for both namespaces
	if !wanted.Contains(referenceOf("LimitRange", "demo", "limits")) {
		t.Errorf("the LimitRange is missing from the wanted set: %v", wanted)
	}
}

func TestWantedLeavesOutTheObjectsThatDoNotPassTheConditions(t *testing.T) {
	desired := &generation.Desired{
		Renderer: testRenderer(t),
		Watches: fakeWatches{objects: map[informer.Scope][]map[string]any{
			namespacesScope: {namespace("team-a"), namespace("kube-system")},
		}},
	}

	policy := desiredPolicy(perNamespace)
	policy.Spec.Conditions = []v1alpha1.ConditionT{{
		Name:   "not-a-system-namespace",
		Engine: "cel",
		Key:    "object.metadata.name != 'kube-system'",
		Value:  "true",
	}}

	wanted, err := desired.For(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !wanted.Contains(quotaOf("team-a")) {
		t.Errorf("team-a is missing from the wanted set: %v", wanted)
	}
	if wanted.Contains(quotaOf("kube-system")) {
		t.Errorf("kube-system did not pass the conditions and it is in the wanted set: %v", wanted)
	}
}

func TestWantedLeavesOutTheObjectsOnTheirWayOut(t *testing.T) {
	terminating := namespace("team-a")
	terminating["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-02T10:00:00Z"

	desired := &generation.Desired{
		Renderer: testRenderer(t),
		Watches: fakeWatches{objects: map[informer.Scope][]map[string]any{
			namespacesScope: {terminating},
		}},
	}

	wanted, err := desired.For(desiredPolicy(perNamespace))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The namespace is going away, so what it wanted goes away with it
	if len(wanted) != 0 {
		t.Errorf("got %d wanted objects, expected none: %v", len(wanted), wanted)
	}
}

func TestWantedIsEmptyWhenThePolicyWatchesNothingThatExists(t *testing.T) {
	desired := &generation.Desired{
		Renderer: testRenderer(t),
		Watches:  fakeWatches{objects: map[informer.Scope][]map[string]any{}},
	}

	wanted, err := desired.For(desiredPolicy(perNamespace))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(wanted) != 0 {
		t.Errorf("got %d wanted objects, expected none", len(wanted))
	}
}

func TestWantedFailsWhenAWatchIsNotSynced(t *testing.T) {
	tests := map[string]struct {
		policy    *v1alpha1.ClusterGenerationPolicy
		notSynced map[informer.Scope]bool
	}{
		"a watched resource": {
			policy:    desiredPolicy(perNamespace),
			notSynced: map[informer.Scope]bool{namespacesScope: true},
		},
		"a source": {
			policy: withSource(desiredPolicy(perNamespace)),
			notSynced: map[informer.Scope]bool{
				{GVR: schema.GroupVersionResource{Version: "v1", Resource: "secrets"}}: true,
			},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			desired := &generation.Desired{
				Renderer: testRenderer(t),
				Watches: fakeWatches{
					objects:   map[informer.Scope][]map[string]any{},
					notSynced: test.notSynced,
				},
			}

			_, err := desired.For(test.policy)
			if !errors.Is(err, generation.ErrNotReady) {
				t.Fatalf("got %v, expected %v", err, generation.ErrNotReady)
			}
		})
	}
}

func TestWantedFailsWhenOneObjectCannotBeRendered(t *testing.T) {
	desired := &generation.Desired{
		Renderer: testRenderer(t),
		Watches: fakeWatches{objects: map[informer.Scope][]map[string]any{
			namespacesScope: {namespace("team-a")},
		}},
	}

	// The second declaration is not an object, and the wanted set must not come out partial
	policy := desiredPolicy(perNamespace, "this is not an object")

	wanted, err := desired.For(policy)
	if err == nil {
		t.Fatalf("expected an error, got %d wanted objects: %v", len(wanted), wanted)
	}
	if wanted != nil {
		t.Errorf("got a partial wanted set with an error: %v", wanted)
	}
}

func withSource(policy *v1alpha1.ClusterGenerationPolicy) *v1alpha1.ClusterGenerationPolicy {
	policy.Spec.Sources = []v1alpha1.SourceGroupT{{
		GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "secrets"},
	}}

	return policy
}

func quotaOf(namespace string) common.ObjectRef {
	return referenceOf("ResourceQuota", namespace, "quota-"+namespace)
}

func referenceOf(kind, namespace, name string) common.ObjectRef {
	return common.ObjectRef{APIVersion: "v1", Kind: kind, Namespace: namespace, Name: name}
}

func TestSetOnlyContainsWhatWasAdded(t *testing.T) {
	set := generation.Set{}

	if set.Contains(quotaOf("nothing")) {
		t.Errorf("an empty set contains an object")
	}

	set.Add(quotaOf("something"))
	if !set.Contains(quotaOf("something")) {
		t.Errorf("the set does not contain the object that was added")
	}
}
