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

package v1alpha1

import (
	admissionV1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TriggerT is what wakes a policy up: the events of some resource types, a schedule, or both
type TriggerT struct {
	// Resources are the resource types whose events wake the policy up
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Resources []ResourceTriggerT `json:"resources,omitempty"`

	// Schedules are cron expressions that wake the policy up with no object in the context
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Schedules []string `json:"schedules,omitempty"`
}

// ResourceTriggerT is a resource type whose events wake the policy up
type ResourceTriggerT struct {
	metav1.GroupVersionResource `json:",inline"`

	// Operations that wake the policy up. When it is empty, the policy decides
	// +listType=set
	// +kubebuilder:validation:MaxItems=8
	// +optional
	Operations []admissionV1.OperationType `json:"operations,omitempty"`

	// Filters select which objects of the type reach the policy. They are plain values:
	// what needs the object or other resources belongs to 'conditions'
	// +optional
	Filters *FiltersT `json:"filters,omitempty"`
}

// FiltersT selects a subset of the objects of a resource type
type FiltersT struct {
	// Namespace selects by the namespace the object lives in
	// +optional
	Namespace *StringMatchT `json:"namespace,omitempty"`

	// Name selects by the name of the object
	// +optional
	Name *StringMatchT `json:"name,omitempty"`

	// Metadata selects by the labels and annotations of the object
	// +optional
	Metadata *MetadataMatchT `json:"metadata,omitempty"`
}

// StringMatchT matches a string against a list of values or a regular expression
type StringMatchT struct {
	// MatchList matches the exact value. When it has entries, MatchRegex is ignored
	// +kubebuilder:validation:MaxItems=64
	// +optional
	MatchList []string `json:"matchList,omitempty"`

	// MatchRegex matches the value against a regular expression
	// +optional
	MatchRegex *RegexMatchT `json:"matchRegex,omitempty"`
}

// RegexMatchT matches a string against a regular expression
type RegexMatchT struct {
	// Expression is the regular expression the value has to match
	Expression string `json:"expression"`

	// Negative inverts the result of the match
	// +kubebuilder:default=false
	// +optional
	Negative bool `json:"negative,omitempty"`
}

// MetadataMatchT matches the metadata of an object. Every entry has to be present
type MetadataMatchT struct {
	// MatchLabels are the labels the object has to carry
	// +optional
	MatchLabels map[string]string `json:"matchLabels,omitempty"`

	// MatchAnnotations are the annotations the object has to carry
	// +optional
	MatchAnnotations map[string]string `json:"matchAnnotations,omitempty"`
}

// SourceGroupT represents a resource-group that will be watched to be injected in templates
type SourceGroupT struct {
	metav1.GroupVersionResource `json:",inline"`

	// Filters select which objects of the type are injected. They accept inline CEL
	// +optional
	Filters *FiltersT `json:"filters,omitempty"`
}

// ConditionT represents a condition that must be passed to meet the policy
type ConditionT struct {
	Name   string `json:"name"`
	Engine string `json:"engine,omitempty"`
	Key    string `json:"key"`
	Value  string `json:"value"`
}

const (
	// ManagedByLabel marks the objects that Admitik wrote
	ManagedByLabel = "admitik.dev/managed-by"

	// ManagedByValue is the value of ManagedByLabel
	ManagedByValue = "admitik"

	// PolicyLabel names the policy that wrote the object
	PolicyLabel = "admitik.dev/policy"

	// PolicyKindLabel names the kind of that policy
	PolicyKindLabel = "admitik.dev/policy-kind"
)
