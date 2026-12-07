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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ObjectDefinitionT describes how one object is rendered
// +kubebuilder:object:generate=true
type ObjectDefinitionT struct {
	Engine   string `json:"engine,omitempty"`
	Template string `json:"template"`
}

// ObjectT is one object a generation policy writes
// +kubebuilder:object:generate=true
type ObjectT struct {
	Definition ObjectDefinitionT `json:"definition"`
}

// ClusterGenerationPolicySpec defines the desired state of ClusterGenerationPolicy
const (
	// DeletionPolicyKeep leaves the generated objects in the cluster when the policy is deleted
	DeletionPolicyKeep string = "Keep"

	// DeletionPolicyDelete removes the objects the policy generated when it is deleted
	DeletionPolicyDelete string = "Delete"
)

// ClusterGenerationPolicySpec defines the desired state of ClusterGenerationPolicy
// +kubebuilder:validation:XValidation:rule="has(self.object) != has(self.objects)",message="set 'object' or 'objects', not both"
// +kubebuilder:validation:XValidation:rule="size(self.triggers.resources) > 0",message="set at least one resource trigger"
// +kubebuilder:validation:XValidation:rule="!has(self.triggers.schedules)",message="a generation policy cannot be scheduled"
// +kubebuilder:validation:XValidation:rule="self.triggers.resources.all(r, !has(r.operations) || r.operations.all(o, o == 'CREATE' || o == 'UPDATE'))",message="a generation policy only wakes up on CREATE and UPDATE"
type ClusterGenerationPolicySpec struct {
	OverwriteExisting bool `json:"overwriteExisting,omitempty"`

	// DeletionPolicy decides what happens to the generated objects when this policy is deleted.
	// Delete removes everything the policy has written, which includes the objects it adopted
	// when 'overwriteExisting' is enabled
	// +kubebuilder:validation:Enum=Keep;Delete
	// +kubebuilder:default=Keep
	// +optional
	DeletionPolicy string `json:"deletionPolicy,omitempty"`

	// PruneOrphans deletes the objects the policy generated and no longer generates: the object
	// that triggered them is gone, the template stopped producing them, or their resource group
	// left 'watchedResources'. A background worker applies it on its interval, not on an event.
	// Independent from 'deletionPolicy', which covers the policy being deleted
	// +optional
	PruneOrphans bool `json:"pruneOrphans,omitempty"`

	// Triggers declares which objects wake the policy up. The objects are rendered as if they
	// had just been created, so a trigger that only wakes up on UPDATE renders like a CREATE
	Triggers TriggerT `json:"triggers"`

	// Sources represents a list of extra resource-groups to watch and inject in templates
	// +listType=map
	// +listMapKey=group
	// +listMapKey=version
	// +listMapKey=resource
	// +optional
	Sources []SourceGroupT `json:"sources,omitempty"`

	// Conditions represents a list of conditions that must be passed to meet the policy
	// +listType=map
	// +listMapKey=name
	// +optional
	Conditions []ConditionT `json:"conditions,omitempty"`

	// Object is the single object this policy generates.
	// Deprecated: use Objects
	// +optional
	Object *ObjectT `json:"object,omitempty"`

	// Objects are the objects this policy generates, each rendered and written in order
	// +optional
	// +kubebuilder:validation:MinItems=1
	Objects []ObjectT `json:"objects,omitempty"`
}

// DeclaredObjects returns the objects the policy generates, from 'objects' or from the
// deprecated 'object'
func (s *ClusterGenerationPolicySpec) DeclaredObjects() []ObjectT {

	if len(s.Objects) > 0 {
		return s.Objects
	}

	if s.Object != nil {
		return []ObjectT{*s.Object}
	}

	return []ObjectT{}
}

// ClusterGenerationPolicyStatus defines the observed state of ClusterGenerationPolicy
type ClusterGenerationPolicyStatus struct {
	// Conditions represent the latest available observations of an object's state
	Conditions []metav1.Condition `json:"conditions"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=clustergenerationpolicies,scope=Cluster
// +kubebuilder:subresource:status

// ClusterGenerationPolicy is the Schema for the clustergenerationpolicies API
type ClusterGenerationPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ClusterGenerationPolicySpec   `json:"spec,omitempty"`
	Status ClusterGenerationPolicyStatus `json:"status,omitempty"`
}

func (p *ClusterGenerationPolicy) GetUniqueIdentifier() string {
	return p.Name
}

func (p *ClusterGenerationPolicy) GetSources() []SourceGroupT {
	return p.Spec.Sources
}

// +kubebuilder:object:root=true

// ClusterGenerationPolicyList contains a list of ClusterGenerationPolicy
type ClusterGenerationPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ClusterGenerationPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ClusterGenerationPolicy{}, &ClusterGenerationPolicyList{})
}
