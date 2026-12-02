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

package cascade

import (
	"context"
	"errors"
	"testing"

	//
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicFake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
)

var (
	configMapsGVR   = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "configmaps"}
	clusterRolesGVR = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
)

// discoveryWith returns a discovery client that knows two resource types
func discoveryWith(t *testing.T, verbs ...string) *fakediscovery.FakeDiscovery {
	t.Helper()

	fake := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	fake.Resources = []*metav1.APIResourceList{
		{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{
				{Name: "configmaps", Namespaced: true, Verbs: verbs},
				{Name: "configmaps/status", Namespaced: true, Verbs: verbs},
				{Name: "events", Namespaced: true, Verbs: verbs},
			},
		},
		{
			GroupVersion: "rbac.authorization.k8s.io/v1",
			APIResources: []metav1.APIResource{
				{Name: "clusterroles", Namespaced: false, Verbs: verbs},
			},
		},
	}

	return fake
}

func object(gvr schema.GroupVersionResource, kind, name, namespace string, labels map[string]any) *unstructured.Unstructured {

	metadata := map[string]any{"name": name}
	if namespace != "" {
		metadata["namespace"] = namespace
	}
	if labels != nil {
		metadata["labels"] = labels
	}

	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": gvr.GroupVersion().String(),
		"kind":       kind,
		"metadata":   metadata,
	}}
}

func provenance(policyName string) map[string]any {
	return map[string]any{
		v1alpha1.ManagedByLabel:  v1alpha1.ManagedByValue,
		v1alpha1.PolicyLabel:     policyName,
		v1alpha1.PolicyKindLabel: "ClusterGenerationPolicy",
	}
}

func newTestReaper(t *testing.T, discovery *fakediscovery.FakeDiscovery, objects ...runtime.Object) (*Reaper, *dynamicFake.FakeDynamicClient) {
	t.Helper()

	client := dynamicFake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			configMapsGVR:   "ConfigMapList",
			clusterRolesGVR: "ClusterRoleList",
		},
		objects...,
	)

	return New(client, discovery), client
}

func TestDeleteByPolicyRemovesEveryObjectOfThePolicy(t *testing.T) {
	discovery := discoveryWith(t, "list", "delete", "get")
	reaper, client := newTestReaper(t, discovery,
		object(configMapsGVR, "ConfigMap", "mine", "default", provenance("my-policy")),
		object(configMapsGVR, "ConfigMap", "mine-in-another-namespace", "other", provenance("my-policy")),
		object(configMapsGVR, "ConfigMap", "of-another-policy", "default", provenance("another-policy")),
		object(configMapsGVR, "ConfigMap", "of-nobody", "default", nil),
		object(clusterRolesGVR, "ClusterRole", "mine-cluster-scoped", "", provenance("my-policy")),
	)

	deleted, err := reaper.DeleteByPolicy(context.Background(), "ClusterGenerationPolicy", "my-policy")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if deleted != 3 {
		t.Errorf("got %d objects deleted, expected 3", deleted)
	}

	// The objects of other policies and the ones without the label are still there
	for _, expected := range []struct {
		gvr       schema.GroupVersionResource
		namespace string
		name      string
	}{
		{configMapsGVR, "default", "of-another-policy"},
		{configMapsGVR, "default", "of-nobody"},
	} {
		if _, err := client.Resource(expected.gvr).Namespace(expected.namespace).
			Get(context.Background(), expected.name, metav1.GetOptions{}); err != nil {
			t.Errorf("the object %s was deleted and should not be: %v", expected.name, err)
		}
	}
}

func TestDeleteByPolicyWithoutObjects(t *testing.T) {
	discovery := discoveryWith(t, "list", "delete", "get")
	reaper, _ := newTestReaper(t, discovery)

	deleted, err := reaper.DeleteByPolicy(context.Background(), "ClusterGenerationPolicy", "my-policy")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if deleted != 0 {
		t.Errorf("got %d objects deleted, expected none", deleted)
	}
}

func TestDeleteByPolicySkipsTheTypesThatCannotBeListedOrDeleted(t *testing.T) {
	discovery := discoveryWith(t, "get")
	reaper, _ := newTestReaper(t, discovery,
		object(configMapsGVR, "ConfigMap", "mine", "default", provenance("my-policy")),
	)

	deleted, err := reaper.DeleteByPolicy(context.Background(), "ClusterGenerationPolicy", "my-policy")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if deleted != 0 {
		t.Errorf("got %d objects deleted, expected none: the types were not listable", deleted)
	}
}

func TestListReturnsWhatIsNeededToDeleteEachObject(t *testing.T) {
	reaper, _ := newTestReaper(t, discoveryWith(t, "list", "delete"),
		object(configMapsGVR, "ConfigMap", "mine", "default", provenance("my-policy")),
		object(clusterRolesGVR, "ClusterRole", "mine-cluster-scoped", "", provenance("my-policy")),
	)

	objects, err := reaper.List(context.Background(), "ClusterGenerationPolicy", "my-policy")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(objects) != 2 {
		t.Fatalf("got %d objects, expected 2", len(objects))
	}

	byName := map[string]Object{}
	for _, object := range objects {
		byName[object.Reference.Name] = object
	}

	namespaced, found := byName["mine"]
	if !found {
		t.Fatalf("the namespaced object is missing: %v", byName)
	}
	if !namespaced.Namespaced || namespaced.Reference.Namespace != "default" {
		t.Errorf("got %+v, expected a namespaced object in 'default'", namespaced)
	}
	if namespaced.Resource != configMapsGVR {
		t.Errorf("got %v as the resource, expected %v", namespaced.Resource, configMapsGVR)
	}
	if namespaced.Reference.Kind != "ConfigMap" {
		t.Errorf("got %q as the kind, expected ConfigMap", namespaced.Reference.Kind)
	}

	clusterScoped, found := byName["mine-cluster-scoped"]
	if !found {
		t.Fatalf("the cluster scoped object is missing: %v", byName)
	}
	if clusterScoped.Namespaced {
		t.Errorf("got %+v, expected a cluster scoped object", clusterScoped)
	}
}

func TestDeleteOptionsCarryTheUIDOfTheListing(t *testing.T) {
	// The fake client drops the delete options, so what the deletion carries is checked here
	options := deleteOptionsFor(Object{UID: "the-uid-of-the-listing"})

	if options.Preconditions == nil || options.Preconditions.UID == nil {
		t.Fatalf("got %+v, expected a uid precondition", options)
	}
	if string(*options.Preconditions.UID) != "the-uid-of-the-listing" {
		t.Errorf("got %q as the precondition, expected the uid of the listing",
			*options.Preconditions.UID)
	}
}

func TestDeleteLeavesAloneAnObjectReplacedSinceTheListing(t *testing.T) {
	reaper, client := newTestReaper(t, discoveryWith(t, "list", "delete"),
		object(configMapsGVR, "ConfigMap", "mine", "default", provenance("my-policy")),
	)

	objects, err := reaper.List(context.Background(), "ClusterGenerationPolicy", "my-policy")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// What the apiserver answers when the uid precondition does not match
	client.PrependReactor("delete", "configmaps",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewConflict(configMapsGVR.GroupResource(), "mine", nil)
		})

	deleted, err := reaper.Delete(context.Background(), objects)
	if err != nil {
		t.Fatalf("a replaced object is not an error: %v", err)
	}
	if deleted != 0 {
		t.Errorf("got %d objects deleted, expected none", deleted)
	}
}

func TestDeleteIgnoresObjectsThatAreAlreadyGone(t *testing.T) {
	reaper, client := newTestReaper(t, discoveryWith(t, "list", "delete"),
		object(configMapsGVR, "ConfigMap", "mine", "default", provenance("my-policy")),
	)

	objects, err := reaper.List(context.Background(), "ClusterGenerationPolicy", "my-policy")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	client.PrependReactor("delete", "configmaps",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewNotFound(configMapsGVR.GroupResource(), "mine")
		})

	deleted, err := reaper.Delete(context.Background(), objects)
	if err != nil {
		t.Fatalf("a missing object is not an error: %v", err)
	}
	if deleted != 0 {
		t.Errorf("got %d objects deleted, expected none", deleted)
	}
}

func TestDeleteByPolicyDeletesWhatItCouldListWhenATypeFails(t *testing.T) {
	reaper, client := newTestReaper(t, discoveryWith(t, "list", "delete"),
		object(configMapsGVR, "ConfigMap", "mine", "default", provenance("my-policy")),
		object(clusterRolesGVR, "ClusterRole", "mine-cluster-scoped", "", provenance("my-policy")),
	)

	// An aggregated API that is down must not block the types that can still be read
	client.PrependReactor("list", "clusterroles",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("the apiserver of the type is down")
		})

	deleted, err := reaper.DeleteByPolicy(context.Background(), "ClusterGenerationPolicy", "my-policy")

	if err == nil {
		t.Error("expected the failure to be reported, so the caller retries")
	}
	if deleted != 1 {
		t.Errorf("got %d objects deleted, expected the one that could be listed", deleted)
	}
	if _, err := client.Resource(configMapsGVR).Namespace("default").
		Get(context.Background(), "mine", metav1.GetOptions{}); err == nil {
		t.Errorf("the object was not deleted")
	}
}

func TestResourceTypesLeavesOutSubresourcesAndEvents(t *testing.T) {
	reaper, _ := newTestReaper(t, discoveryWith(t, "list", "delete"))

	resources, err := reaper.resourceTypes()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got := []string{}
	for _, resource := range resources {
		got = append(got, resource.Resource)
	}

	for _, unexpected := range []string{"configmaps/status", "events"} {
		for _, resource := range got {
			if resource == unexpected {
				t.Errorf("%s should not be swept", unexpected)
			}
		}
	}

	if len(got) != 2 {
		t.Errorf("got %v, expected configmaps and clusterroles", got)
	}
}

func TestSelectorFor(t *testing.T) {
	selector := selectorFor("ClusterGenerationPolicy", "my-policy")

	expected := "admitik.dev/managed-by=admitik,admitik.dev/policy-kind=ClusterGenerationPolicy,admitik.dev/policy=my-policy"
	if selector != expected {
		t.Errorf("got %q, expected %q", selector, expected)
	}
}
