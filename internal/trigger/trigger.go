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

// Package trigger decides which objects wake a policy up: the filters a resource trigger declares
// and the watch scope those filters allow
package trigger

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	//
	admissionV1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/informer"
)

// Filter is one compiled resource trigger: its resource type, its operations and its filters
type Filter struct {
	// Resource is the resource type the trigger declares
	Resource schema.GroupVersionResource

	// Operations are the ones that wake the policy up, as declared
	Operations []admissionV1.OperationType

	namespace   *stringMatch
	name        *stringMatch
	labels      map[string]string
	annotations map[string]string
}

// Compiled is the set of triggers of a policy, ready to be evaluated
type Compiled []Filter

// stringMatch is one value matched by a list or by a regular expression
type stringMatch struct {
	list     []string
	regex    *regexp.Regexp
	negative bool
}

// Compile builds the filters of every resource trigger
func Compile(resources []v1alpha1.ResourceTriggerT) (Compiled, error) {

	compiled := make(Compiled, 0, len(resources))
	var compileErrors []error

	for _, resource := range resources {

		filter, err := compileFilter(resource)
		if err != nil {
			compileErrors = append(compileErrors, fmt.Errorf("%s: %w", GVR(resource), err))
		}

		compiled = append(compiled, filter)
	}

	return compiled, errors.Join(compileErrors...)
}

// CompileFilter builds the predicates of a filter, without a resource type. Sources use it
func CompileFilter(filters *v1alpha1.FiltersT) (Filter, error) {

	if filters == nil {
		return Filter{}, nil
	}

	namespace, err := newStringMatch(filters.Namespace)
	if err != nil {
		return Filter{}, fmt.Errorf("namespace filter: %w", err)
	}

	name, err := newStringMatch(filters.Name)
	if err != nil {
		return Filter{}, fmt.Errorf("name filter: %w", err)
	}

	compiled := Filter{namespace: namespace, name: name}
	if filters.Metadata != nil {
		compiled.labels = filters.Metadata.MatchLabels
		compiled.annotations = filters.Metadata.MatchAnnotations
	}

	return compiled, nil
}

// ErrPlaceholder is returned when a trigger filter carries an inline expression. A trigger decides
// whether the policy runs, so there is nothing to resolve the expression with
var ErrPlaceholder = errors.New("a trigger filter cannot use '{{cel:' placeholders: use 'conditions' instead")

// compileFilter builds the filter of one resource trigger
func compileFilter(resource v1alpha1.ResourceTriggerT) (Filter, error) {

	if hasPlaceholder(resource.Filters) {
		return Filter{Resource: GVR(resource)}, ErrPlaceholder
	}

	filter, err := CompileFilter(resource.Filters)
	if err != nil {
		return Filter{Resource: GVR(resource)}, err
	}

	filter.Resource = GVR(resource)
	filter.Operations = resource.Operations

	return filter, nil
}

// newStringMatch compiles one string match
func newStringMatch(match *v1alpha1.StringMatchT) (*stringMatch, error) {

	if match == nil {
		return nil, nil
	}

	compiled := &stringMatch{list: match.MatchList}
	if match.MatchRegex == nil {
		return compiled, nil
	}

	expression, err := regexp.Compile(match.MatchRegex.Expression)
	if err != nil {
		return nil, fmt.Errorf("invalid regular expression %q: %w", match.MatchRegex.Expression, err)
	}

	compiled.regex = expression
	compiled.negative = match.MatchRegex.Negative

	return compiled, nil
}

// matches reports whether the value passes. Without a match, every value passes
func (m *stringMatch) matches(value string) bool {

	if m == nil {
		return true
	}

	// The list has precedence: a regex next to it is ignored
	if len(m.list) > 0 {
		return slices.Contains(m.list, value)
	}

	if m.regex == nil {
		return true
	}

	return m.regex.MatchString(value) != m.negative
}

// MatchesObject reports whether the object passes the filters of this trigger
func (f Filter) MatchesObject(object map[string]any) bool {

	metadata, isMap := object["metadata"].(map[string]any)
	if !isMap {
		return f.empty()
	}

	namespace, _ := metadata["namespace"].(string)
	name, _ := metadata["name"].(string)
	objectLabels, _ := metadata["labels"].(map[string]any)
	objectAnnotations, _ := metadata["annotations"].(map[string]any)

	return f.Matches(namespace, name, objectLabels, objectAnnotations)
}

// Matches reports whether the metadata passes the filters of this trigger
func (f Filter) Matches(namespace, name string, objectLabels, objectAnnotations map[string]any) bool {

	return f.namespace.matches(namespace) &&
		f.name.matches(name) &&
		carriesAll(objectLabels, f.labels) &&
		carriesAll(objectAnnotations, f.annotations)
}

// NeedsObject reports whether the filters read the labels or the annotations of the object
func (f Filter) NeedsObject() bool {
	return len(f.labels) > 0 || len(f.annotations) > 0
}

// empty reports whether the filter accepts every object
func (f Filter) empty() bool {
	return f.namespace == nil && f.name == nil && len(f.labels) == 0 && len(f.annotations) == 0
}

// carriesAll reports whether every expected entry is present with its value
func carriesAll(source map[string]any, expected map[string]string) bool {

	for key, value := range expected {

		actual, found := source[key]
		if !found {
			return false
		}

		text, isString := actual.(string)
		if !isString || text != value {
			return false
		}
	}

	return true
}

// Covers reports whether one of the triggers of the resource type covers the object
func (c Compiled) Covers(resource schema.GroupVersionResource, object map[string]any) bool {

	for _, filter := range c {
		if filter.Resource != resource {
			continue
		}

		if filter.MatchesObject(object) {
			return true
		}
	}

	return false
}

// Accepts reports whether an event of a scope wakes the policy up: the trigger has to cover the
// operation and the object has to pass its filters. A trigger that does not declare operations
// uses the fallback ones
func (c Compiled) Accepts(
	scope informer.Scope, operation string, object map[string]any, fallback []admissionV1.OperationType,
) bool {

	for _, filter := range c {

		if filter.Resource != scope.GVR {
			continue
		}

		declared := filter.Operations
		if len(declared) == 0 {
			declared = fallback
		}

		if !slices.Contains(Operations(declared, fallback), operation) {
			continue
		}

		if filter.MatchesObject(object) {
			return true
		}
	}

	return false
}

// Cache keeps the compiled triggers of the policies it has seen. A policy is compiled again when
// its resource version changes, so the regular expressions are not built on every request.
// A nil cache compiles every time and remembers nothing
type Cache struct {
	mu      sync.RWMutex
	entries map[string]entry
}

// entry is what the cache remembers of one policy
type entry struct {
	resourceVersion string
	compiled        Compiled
}

// Compile returns the compiled triggers of a policy, compiling them the first time or when the
// policy changes
func (c *Cache) Compile(
	name, resourceVersion string, resources []v1alpha1.ResourceTriggerT,
) (Compiled, error) {

	if c == nil {
		return Compile(resources)
	}

	if cached, found := c.get(name, resourceVersion); found {
		return cached, nil
	}

	compiled, err := Compile(resources)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]entry{}
	}
	c.entries[name] = entry{resourceVersion: resourceVersion, compiled: compiled}
	c.mu.Unlock()

	return compiled, nil
}

// get returns the compiled triggers of the policy when they are still valid
func (c *Cache) get(name, resourceVersion string) (Compiled, bool) {

	c.mu.RLock()
	defer c.mu.RUnlock()

	cached, found := c.entries[name]
	if !found || cached.resourceVersion != resourceVersion {
		return nil, false
	}

	return cached.compiled, true
}

// GVR returns the resource type the trigger refers to
func GVR(resource v1alpha1.ResourceTriggerT) schema.GroupVersionResource {

	return schema.GroupVersionResource{
		Group:    resource.Group,
		Version:  resource.Version,
		Resource: resource.Resource,
	}
}

// Scope returns the watch scope of one resource trigger, as narrow as its filters allow. The scope
// is always usable: when the resource type cannot be resolved the namespace is left open and the
// error says why
func Scope(mapper meta.RESTMapper, resource v1alpha1.ResourceTriggerT) (informer.Scope, error) {

	scope := informer.Scope{GVR: GVR(resource)}

	namespaced, err := isNamespaced(mapper, scope.GVR)
	if err != nil || !namespaced {
		return scope, err
	}

	filters := filtersOf(resource)

	if value, isSingle := singleValue(filters.Namespace); isSingle {
		scope.Namespace = value
	}

	if value, isSingle := singleValue(filters.Name); isSingle {
		scope.Name = value
	}

	scope.LabelSelector = labelSelector(filters.Metadata)

	return scope, nil
}

// Scopes returns the scope of every resource trigger, without duplicates. A trigger that cannot be
// resolved keeps its scope as wide as possible and the error says why
func Scopes(mapper meta.RESTMapper, resources []v1alpha1.ResourceTriggerT) ([]informer.Scope, error) {

	scopes := make([]informer.Scope, 0, len(resources))
	var resolveErrors []error

	for _, resource := range resources {

		scope, err := Scope(mapper, resource)
		if err != nil {
			resolveErrors = append(resolveErrors, fmt.Errorf("%s: %w", GVR(resource), err))
		}

		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}

	return scopes, errors.Join(resolveErrors...)
}

// Operations returns the names of the operations a trigger declares that the integration supports.
// The catch-all becomes the supported ones
func Operations(declared, supported []admissionV1.OperationType) []string {

	names := operationNames(declared)
	if slices.Contains(declared, admissionV1.OperationAll) {
		names = operationNames(supported)
	}

	supportedNames := operationNames(supported)

	kept := make([]string, 0, len(names))
	for _, name := range names {
		if slices.Contains(supportedNames, name) {
			kept = append(kept, name)
		}
	}

	return kept
}

// operationNames returns the operations as plain strings
func operationNames(operations []admissionV1.OperationType) []string {

	names := make([]string, 0, len(operations))
	for _, operation := range operations {
		names = append(names, string(operation))
	}

	return names
}

// hasPlaceholder reports whether any value of the filters carries an inline expression
func hasPlaceholder(filters *v1alpha1.FiltersT) bool {

	if filters == nil {
		return false
	}

	values := []string{}
	for _, match := range []*v1alpha1.StringMatchT{filters.Namespace, filters.Name} {
		if match == nil {
			continue
		}

		values = append(values, match.MatchList...)
		if match.MatchRegex != nil {
			values = append(values, match.MatchRegex.Expression)
		}
	}

	if filters.Metadata != nil {
		for key, value := range filters.Metadata.MatchLabels {
			values = append(values, key, value)
		}
		for key, value := range filters.Metadata.MatchAnnotations {
			values = append(values, key, value)
		}
	}

	for _, value := range values {
		if strings.Contains(value, "{{") {
			return true
		}
	}

	return false
}

// filtersOf returns the filters of a trigger, empty when it declares none
func filtersOf(resource v1alpha1.ResourceTriggerT) *v1alpha1.FiltersT {

	if resource.Filters == nil {
		return &v1alpha1.FiltersT{}
	}

	return resource.Filters
}

// singleValue returns the only value a match holds, when there is exactly one
func singleValue(match *v1alpha1.StringMatchT) (string, bool) {

	if match == nil || len(match.MatchList) != 1 || match.MatchList[0] == "" {
		return "", false
	}

	return match.MatchList[0], true
}

// labelSelector returns the selector of the labels a trigger requires, empty when there are none
func labelSelector(metadata *v1alpha1.MetadataMatchT) string {

	if metadata == nil || len(metadata.MatchLabels) == 0 {
		return ""
	}

	return labels.SelectorFromSet(metadata.MatchLabels).String()
}

// isNamespaced reports whether the resource type lives in a namespace
func isNamespaced(mapper meta.RESTMapper, gvr schema.GroupVersionResource) (bool, error) {

	if mapper == nil {
		return false, nil
	}

	kind, err := mapper.KindFor(gvr)
	if err != nil {
		return false, fmt.Errorf("cannot resolve the kind: %w", err)
	}

	mapping, err := mapper.RESTMapping(kind.GroupKind(), kind.Version)
	if err != nil {
		return false, fmt.Errorf("cannot resolve the scope: %w", err)
	}

	return mapping.Scope.Name() == meta.RESTScopeNameNamespace, nil
}
