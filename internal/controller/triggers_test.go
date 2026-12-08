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

package controller_test

import (
	"slices"
	"testing"

	//
	admissionregv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/controller"
)

func trigger(group, resource string, operations ...admissionregv1.OperationType) v1alpha1.ResourceTriggerT {
	return v1alpha1.ResourceTriggerT{
		GroupVersionResource: metav1.GroupVersionResource{Group: group, Version: "v1", Resource: resource},
		Operations:           operations,
	}
}

func TestWatchedTypes(t *testing.T) {
	tests := map[string]struct {
		resources []v1alpha1.ResourceTriggerT
		expected  []string
	}{
		"one resource with several operations": {
			resources: []v1alpha1.ResourceTriggerT{
				trigger("", "namespaces", admissionregv1.Create, admissionregv1.Update)},
			expected: []string{"/v1/namespaces/CREATE", "/v1/namespaces/UPDATE"},
		},
		"the wildcard expands to every operation": {
			resources: []v1alpha1.ResourceTriggerT{
				trigger("apps", "deployments", admissionregv1.OperationAll)},
			expected: []string{
				"apps/v1/deployments/CREATE",
				"apps/v1/deployments/UPDATE",
				"apps/v1/deployments/DELETE",
				"apps/v1/deployments/CONNECT",
			},
		},
		"unsupported operations are skipped": {
			resources: []v1alpha1.ResourceTriggerT{
				trigger("", "secrets", admissionregv1.Create, "NOPE")},
			expected: []string{"/v1/secrets/CREATE"},
		},
		"the same resource declared twice is registered once": {
			resources: []v1alpha1.ResourceTriggerT{
				trigger("", "pods", admissionregv1.Create),
				trigger("", "pods", admissionregv1.Create)},
			expected: []string{"/v1/pods/CREATE"},
		},
		"two resources share the policy": {
			resources: []v1alpha1.ResourceTriggerT{
				trigger("", "pods", admissionregv1.Create),
				trigger("apps", "deployments", admissionregv1.Update)},
			expected: []string{"/v1/pods/CREATE", "apps/v1/deployments/UPDATE"},
		},
		"a trigger without operations registers nothing": {
			resources: []v1alpha1.ResourceTriggerT{trigger("", "pods")},
			expected:  []string{},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got := controller.WatchedTypes(test.resources)
			if !slices.Equal(got, test.expected) {
				t.Errorf("got %v, expected %v", got, test.expected)
			}
		})
	}
}
