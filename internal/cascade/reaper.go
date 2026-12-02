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
	"fmt"
	"slices"
	"strings"

	//
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/common"
)

const (
	// pageSize is how many objects are requested at a time
	pageSize = 500

	// ignoredResource is left out of the sweep: there are thousands of them and they come and go
	ignoredResource = "events"
)

// Object is one object a policy wrote, with what is needed to remove it
type Object struct {
	// Reference identifies the object
	Reference common.ObjectRef

	// PolicyName is the policy that wrote it, as its label says
	PolicyName string

	// Resource is the resource type the object belongs to
	Resource schema.GroupVersionResource

	// Namespaced reports whether the object lives in a namespace
	Namespaced bool

	// UID is the identity of the object when it was listed
	UID types.UID
}

// Reaper finds and removes the objects a policy wrote. There is no way to list across resource
// types, so it asks discovery what exists
type Reaper struct {
	client    dynamic.Interface
	discovery discovery.DiscoveryInterface
}

func New(client dynamic.Interface, discoveryClient discovery.DiscoveryInterface) *Reaper {
	return &Reaper{client: client, discovery: discoveryClient}
}

// ListByPolicy returns every object written by a policy of that kind, grouped by policy name.
// It is one sweep for the whole kind, so a pass over several policies does not repeat it
func (r *Reaper) ListByPolicy(ctx context.Context, policyKind string) (map[string][]Object, error) {

	objects, err := r.listEverywhere(ctx, ObjectsOfKindSelector(policyKind))

	grouped := map[string][]Object{}
	for _, object := range objects {
		grouped[object.PolicyName] = append(grouped[object.PolicyName], object)
	}

	return grouped, err
}

// List returns every object labelled with the policy
func (r *Reaper) List(ctx context.Context, policyKind, policyName string) ([]Object, error) {
	return r.listEverywhere(ctx, selectorFor(policyKind, policyName))
}

// listEverywhere sweeps every resource type looking for the objects that match the selector
func (r *Reaper) listEverywhere(ctx context.Context, selector string) ([]Object, error) {

	resources, resourcesErr := r.resourceTypes()

	listed := []Object{}
	var listErrors []error

	for _, resource := range resources {

		objects, err := r.list(ctx, resource.GroupVersionResource, selector)
		if err != nil {
			listErrors = append(listErrors, err)
			continue
		}

		for _, object := range objects {
			listed = append(listed, Object{
				Reference:  common.ObjectRefOfObject(object),
				PolicyName: policyNameOf(object),
				Resource:   resource.GroupVersionResource,
				Namespaced: resource.Namespaced,
				UID:        uidOf(object),
			})
		}
	}

	return listed, errors.Join(append(listErrors, resourcesErr)...)
}

// Delete removes the objects and returns how many were removed. An object that is already gone
// is not an error, and neither is one that was replaced since it was listed: the uid precondition
// leaves the new one alone
func (r *Reaper) Delete(ctx context.Context, objects []Object) (int, error) {

	deleted := 0
	var deleteErrors []error

	for _, object := range objects {

		resourceClient := r.client.Resource(object.Resource)
		namespacedClient := dynamic.ResourceInterface(resourceClient)
		if object.Namespaced {
			namespacedClient = resourceClient.Namespace(object.Reference.Namespace)
		}

		err := namespacedClient.Delete(ctx, object.Reference.Name, deleteOptionsFor(object))

		switch {
		case apierrors.IsNotFound(err), apierrors.IsConflict(err), apierrors.IsGone(err):
			continue
		case err != nil:
			deleteErrors = append(deleteErrors, fmt.Errorf("error deleting %s/%s: %w",
				object.Resource, object.Reference.Name, err))
			continue
		}

		deleted++
	}

	return deleted, errors.Join(deleteErrors...)
}

// deleteOptionsFor returns the options one deletion carries: the uid the object had when it was
// listed, so a policy that writes it again while the pass runs is not deleted
func deleteOptionsFor(object Object) metav1.DeleteOptions {
	return metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &object.UID}}
}

// DeleteByPolicy removes every object the policy wrote. It is what a policy deletion leaves behind.
// What could be listed is deleted even when some resource type could not be read, so a broken type
// does not block the rest; the caller gets the error back and retries
func (r *Reaper) DeleteByPolicy(ctx context.Context, policyKind, policyName string) (int, error) {

	objects, listErr := r.List(ctx, policyKind, policyName)

	deleted, deleteErr := r.Delete(ctx, objects)

	return deleted, errors.Join(listErr, deleteErr)
}

// resourceType is a resource type the sweep has to look at
type resourceType struct {
	schema.GroupVersionResource
	Namespaced bool
}

// resourceTypes returns the resource types that can hold objects written by a policy
func (r *Reaper) resourceTypes() ([]resourceType, error) {

	_, resourceLists, err := r.discovery.ServerGroupsAndResources()

	resources := []resourceType{}
	for _, resourceList := range resourceLists {

		group, version := groupAndVersion(resourceList.GroupVersion)

		for _, resource := range resourceList.APIResources {

			// Subresources, events and the types that cannot be listed or deleted are not worth a call
			if strings.Contains(resource.Name, "/") {
				continue
			}
			if resource.Name == ignoredResource {
				continue
			}
			if !slices.Contains(resource.Verbs, "list") || !slices.Contains(resource.Verbs, "delete") {
				continue
			}

			resources = append(resources, resourceType{
				GroupVersionResource: schema.GroupVersionResource{
					Group:    group,
					Version:  version,
					Resource: resource.Name,
				},
				Namespaced: resource.Namespaced,
			})
		}
	}

	return resources, err
}

// list returns every object of a resource type carrying the selector
func (r *Reaper) list(ctx context.Context, gvr schema.GroupVersionResource, selector string) ([]map[string]any, error) {

	cached := []map[string]any{}
	options := metav1.ListOptions{LabelSelector: selector, Limit: pageSize}

	for {
		list, err := r.client.Resource(gvr).List(ctx, options)
		if err != nil {
			return nil, fmt.Errorf("error listing %s: %w", gvr, err)
		}

		for index := range list.Items {
			cached = append(cached, list.Items[index].Object)
		}

		if list.GetContinue() == "" {
			return cached, nil
		}

		options.Continue = list.GetContinue()
	}
}

// selectorFor returns the label selector that matches what one policy wrote
func selectorFor(policyKind, policyName string) string {

	return strings.Join([]string{
		ObjectsOfKindSelector(policyKind),
		v1alpha1.PolicyLabel + "=" + policyName,
	}, ",")
}

// ObjectsOfKindSelector returns the label selector that matches what any policy of that kind wrote
func ObjectsOfKindSelector(policyKind string) string {

	return strings.Join([]string{
		v1alpha1.ManagedByLabel + "=" + v1alpha1.ManagedByValue,
		v1alpha1.PolicyKindLabel + "=" + policyKind,
	}, ",")
}

// policyNameOf returns the policy label of a listed object
func policyNameOf(object map[string]any) string {

	metadata, isMap := object["metadata"].(map[string]any)
	if !isMap {
		return ""
	}

	labels, isMap := metadata["labels"].(map[string]any)
	if !isMap {
		return ""
	}

	name, _ := labels[v1alpha1.PolicyLabel].(string)
	return name
}

// groupAndVersion splits a discovery group version, where the core group comes without a group
func groupAndVersion(groupVersion string) (group, version string) {

	parts := strings.Split(groupVersion, "/")
	if len(parts) == 1 {
		return "", parts[0]
	}

	return parts[0], parts[1]
}

// uidOf returns the identity of an object, empty when it has none
func uidOf(object map[string]any) types.UID {
	metadata, isMap := object["metadata"].(map[string]any)
	if !isMap {
		return ""
	}

	uid, _ := metadata["uid"].(string)
	return types.UID(uid)
}
