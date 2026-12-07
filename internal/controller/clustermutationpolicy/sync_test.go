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

package clustermutationpolicy

import (
	"context"
	"slices"
	"testing"

	//
	admissionregv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	policyStore "github.com/admitikcore/admitik/internal/policystore"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme for v1alpha1: %v", err)
	}
	if err := admissionregv1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme for admissionregistration: %v", err)
	}

	return scheme
}

func newTestReconciler(t *testing.T, elected <-chan struct{}, objects ...client.Object) (*ClusterMutationPolicyReconciler, *policyStore.PolicyStore[*v1alpha1.ClusterMutationPolicy]) {
	t.Helper()

	scheme := testScheme(t)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	registry := policyStore.NewPolicyStore[*v1alpha1.ClusterMutationPolicy]()

	return &ClusterMutationPolicyReconciler{
		Client: fakeClient,
		Scheme: scheme,
		Options: ClusterMutationPolicyControllerOptions{
			WebhookTimeout: 10,
			Elected:        elected,
		},
		Dependencies: ClusterMutationPolicyControllerDependencies{
			ClusterMutationPolicyRegistry: registry,
		},
	}, registry
}

func closedChannel() <-chan struct{} {
	elected := make(chan struct{})
	close(elected)

	return elected
}

func policyWith(name string, priority int, resources ...v1alpha1.ResourceTriggerT) *v1alpha1.ClusterMutationPolicy {

	return &v1alpha1.ClusterMutationPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.ClusterMutationPolicySpec{
			Priority: priority,
			Triggers: v1alpha1.TriggerT{Resources: resources},
		},
	}
}

func resourceGroup(operations ...admissionregv1.OperationType) v1alpha1.ResourceTriggerT {
	return v1alpha1.ResourceTriggerT{
		GroupVersionResource: metav1.GroupVersionResource{Version: "v1", Resource: "namespaces"},
		Operations:           operations,
	}
}

func TestReconcileKeepsTheStoreUpdatedWhenNotLeader(t *testing.T) {
	notElected := make(chan struct{})
	policy := policyWith("mutation", 0, resourceGroup(admissionregv1.Create))

	reconciler, registry := newTestReconciler(t, notElected, policy)

	if err := reconciler.ReconcileClusterMutationPolicy(context.Background(), watch.Modified, policy); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Every replica needs the policy in the store: that is what the admission server reads
	stored := registry.Store.GetResources("/v1/namespaces/CREATE")
	if len(stored) != 1 {
		t.Fatalf("got %d policies in the store, expected 1", len(stored))
	}
}

func TestReconcileDoesNotWriteTheWebhookWhenNotLeader(t *testing.T) {
	notElected := make(chan struct{})
	policy := policyWith("mutation", 0, resourceGroup(admissionregv1.Create))

	reconciler, _ := newTestReconciler(t, notElected, policy)

	if err := reconciler.ReconcileClusterMutationPolicy(context.Background(), watch.Modified, policy); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	err := reconciler.Get(context.Background(),
		types.NamespacedName{Name: MutatingWebhookConfigurationName}, &admissionregv1.MutatingWebhookConfiguration{})
	if err == nil {
		t.Error("a replica that is not the leader wrote the webhook configuration")
	}
}

func TestReconcileWritesTheWebhookWhenLeader(t *testing.T) {
	policy := policyWith("mutation", 0, resourceGroup(admissionregv1.Create))
	reconciler, _ := newTestReconciler(t, closedChannel(), policy)

	if err := reconciler.ReconcileClusterMutationPolicy(context.Background(), watch.Modified, policy); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	err := reconciler.Get(context.Background(),
		types.NamespacedName{Name: MutatingWebhookConfigurationName}, &admissionregv1.MutatingWebhookConfiguration{})
	if err != nil {
		t.Errorf("the leader did not write the webhook configuration: %v", err)
	}
}

func TestReconcileOrdersTheCollectionByPriorityAndName(t *testing.T) {
	policies := []*v1alpha1.ClusterMutationPolicy{
		policyWith("zzz", 10, resourceGroup(admissionregv1.Create)),
		policyWith("aaa", 10, resourceGroup(admissionregv1.Create)),
		policyWith("mmm", 5, resourceGroup(admissionregv1.Create)),
	}

	for _, policy := range policies {
		reconciler, registry := newTestReconciler(t, closedChannel(), policy)

		if err := reconciler.ReconcileClusterMutationPolicy(context.Background(), watch.Modified, policy); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		stored := registry.Store.GetResources("/v1/namespaces/CREATE")
		if len(stored) != 1 {
			t.Fatalf("got %d policies, expected 1", len(stored))
		}
	}

	// Reconciling them in one store, in a different order, must produce the same result
	reconciler, registry := newTestReconciler(t, closedChannel())
	for _, policy := range []*v1alpha1.ClusterMutationPolicy{policies[2], policies[0], policies[1]} {
		if err := reconciler.ReconcileClusterMutationPolicy(context.Background(), watch.Modified, policy); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	stored := registry.Store.GetResources("/v1/namespaces/CREATE")
	got := []string{}
	for _, policy := range stored {
		got = append(got, policy.Name)
	}

	expected := []string{"mmm", "aaa", "zzz"}
	if !slices.Equal(got, expected) {
		t.Errorf("got %v, expected %v", got, expected)
	}
}
