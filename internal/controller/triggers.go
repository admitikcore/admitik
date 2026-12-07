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

package controller

import (
	"slices"
	"strings"

	//
	admissionregv1 "k8s.io/api/admissionregistration/v1"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
)

// AdmissionOperations are the operations an admission policy can intercept
var AdmissionOperations = []admissionregv1.OperationType{
	admissionregv1.Create,
	admissionregv1.Update,
	admissionregv1.Delete,
	admissionregv1.Connect,
}

// WatchedTypes returns the registry keys of every resource trigger, expressed as
// {group}/{version}/{resource}/{operation}. The catch-all operation expands to all of them
func WatchedTypes(resources []v1alpha1.ResourceTriggerT) []string {

	watched := []string{}

	for _, resource := range resources {

		operations := resource.Operations
		if slices.Contains(operations, admissionregv1.OperationAll) {
			operations = AdmissionOperations
		}

		for _, operation := range operations {

			if !slices.Contains(AdmissionOperations, operation) {
				continue
			}

			watchedType := strings.Join([]string{
				resource.Group,
				resource.Version,
				resource.Resource,
				string(operation),
			}, "/")

			if !slices.Contains(watched, watchedType) {
				watched = append(watched, watchedType)
			}
		}
	}

	return watched
}
