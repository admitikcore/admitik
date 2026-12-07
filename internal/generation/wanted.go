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

package generation

import (
	"errors"
	"fmt"

	//
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/common"
	"github.com/admitikcore/admitik/internal/informer"
	"github.com/admitikcore/admitik/internal/trigger"
)

// ErrNotReady is returned when the objects a policy watches are not in the cache yet
var ErrNotReady = errors.New("the watched objects are not ready")

// Set is a collection of object references
type Set map[common.ObjectRef]struct{}

// Add puts a reference in the set
func (s Set) Add(reference common.ObjectRef) {
	s[reference] = struct{}{}
}

// Contains reports whether the set holds the reference
func (s Set) Contains(reference common.ObjectRef) bool {
	_, found := s[reference]
	return found
}

// Watches is the cache the objects a policy watches are read from. informer.Pool implements it
type Watches interface {
	// Snapshot returns the cached objects of a scope
	Snapshot(scope informer.Scope) informer.Snapshot

	// ScopeSynced reports whether the scope has an informer with a filled cache
	ScopeSynced(scope informer.Scope) bool
}

// Desired computes the objects a policy wants in the cluster right now. It does not look at what
// the cluster holds, only at the objects the policy watches
type Desired struct {
	Renderer *Renderer
	Watches  Watches

	// Mapper resolves the scope of a trigger, so the watches asked for here are the ones the
	// background controller registered
	Mapper meta.RESTMapper
}

// For returns every object the policy generates for the objects it watches, read from the
// informer cache. It stops at the first object it cannot render: a partial set would make the
// worker delete objects that are still wanted.
//
// Every object is rendered as if it had just been created. A policy whose template or conditions
// branch on the operation has more than one answer for the same object, and pruning is not for it
func (d *Desired) For(policy *v1alpha1.ClusterGenerationPolicy) (Set, error) {

	wanted := Set{}

	scopes, scopesErr := d.scopesOf(policy)
	if scopesErr != nil {
		return nil, scopesErr
	}

	// Without a filled cache the policy would look like it wants nothing, and the worker would
	// delete everything it ever wrote. A missing source is the same problem: the objects would be
	// rendered without it and their names and namespaces could point somewhere else
	for _, scope := range scopes {
		if !d.Watches.ScopeSynced(scope) {
			return nil, fmt.Errorf("watch %s: %w", scope, ErrNotReady)
		}
	}

	for _, resource := range policy.Spec.Triggers.Resources {

		scope, err := trigger.Scope(d.Mapper, resource)
		if err != nil {
			return nil, err
		}

		filter, err := trigger.CompileFilter(resource.Filters)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", trigger.GVR(resource), err)
		}

		for _, object := range d.Watches.Snapshot(scope).Objects {

			// An object on its way out does not want anything: its generated objects are
			// reaped now, not when its last finalizer is done
			if BeingDeleted(*object) {
				continue
			}

			// The watch can be wider than the filters: what they leave out wants nothing
			if !filter.MatchesObject(*object) {
				continue
			}

			result := d.Renderer.Render(policy, Event{Type: watch.Added, Object: *object})
			if err := errors.Join(result.Err, result.SourcesErr); err != nil {
				return nil, fmt.Errorf("object %s: %w",
					common.ObjectRefOfObject(*object), err)
			}

			// A policy whose conditions do not match an object does not want anything for it
			if !result.Passed {
				continue
			}

			for _, rendered := range result.Objects {
				wanted.Add(rendered.Reference)
			}
		}
	}

	return wanted, nil
}

// BeingDeleted reports whether the object carries a deletion timestamp, so it is on its way out
func BeingDeleted(object map[string]any) bool {

	metadata, isMap := object["metadata"].(map[string]any)
	if !isMap {
		return false
	}

	deletionTimestamp, exists := metadata["deletionTimestamp"]
	return exists && deletionTimestamp != nil && deletionTimestamp != ""
}

// scopesOf returns the watches a policy needs filled: the ones of its triggers and its sources
func (d *Desired) scopesOf(policy *v1alpha1.ClusterGenerationPolicy) ([]informer.Scope, error) {

	scopes, scopesErr := trigger.Scopes(d.Mapper, policy.Spec.Triggers.Resources)

	for _, source := range policy.Spec.Sources {
		scopes = append(scopes, informer.Scope{
			GVR: schema.GroupVersionResource{
				Group:    source.Group,
				Version:  source.Version,
				Resource: source.Resource,
			},
		})
	}

	return scopes, scopesErr
}
