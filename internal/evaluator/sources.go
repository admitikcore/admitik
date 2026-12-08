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

package evaluator

import (
	"errors"
	"fmt"
	"hash/fnv"
	"reflect"
	"strconv"
	"strings"

	//
	"k8s.io/apimachinery/pkg/runtime/schema"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/informer"
	"github.com/admitikcore/admitik/internal/policystore"
	"github.com/admitikcore/admitik/internal/template"
	"github.com/admitikcore/admitik/internal/trigger"
)

// versionOf returns a short identifier for the injected sources, empty when there are none
func versionOf(parts []string) string {

	if len(parts) == 0 {
		return ""
	}

	digest := fnv.New64a()
	_, _ = digest.Write([]byte(strings.Join(parts, "|")))

	return strconv.FormatUint(digest.Sum64(), 16)
}

// FetchPolicySources TODO
func fetchSources[T policystore.PolicyResourceI](
	engines *template.Registry,
	pool *informer.Pool,
	policy T,
	injectedData *template.InjectedData,
) (results map[int][]map[string]any, err error) {

	var tmpErrors []error

	results = make(map[int][]map[string]any)

	// The version describes what is going to be injected, so engines can reuse work between
	// requests: it changes when the cache changes or when a filter resolves to something else
	versionParts := make([]string, 0, len(policy.GetSources()))

	for sourceIndex, sourceItem := range policy.GetSources() {

		gvr := schema.GroupVersionResource{
			Group:    sourceItem.Group,
			Version:  sourceItem.Version,
			Resource: sourceItem.Resource}

		snapshot := pool.Snapshot(informer.Scope{GVR: gvr})

		// Deep copy to avoid mutating the original policy (full of pointers, dude)
		sourceItemCopy := sourceItem.DeepCopy()

		// Resolve CEL expressions in filters
		if localErr := resolveInlineCelExpressionsRecursive(engines, reflect.ValueOf(sourceItemCopy.Filters), injectedData); localErr != nil {
			tmpErrors = append(tmpErrors, fmt.Errorf("failed to resolve CEL in filters for GVR '%v': %v", resourceID(gvr), localErr))
			results[sourceIndex] = []map[string]any{}
			continue
		}

		versionParts = append(versionParts, fmt.Sprintf("%d:%s@%d:%v",
			sourceIndex, resourceID(gvr), snapshot.Version, sourceItemCopy.Filters))

		// Filter resources
		filtered, localErr := filterResources(snapshot.Objects, sourceItemCopy.Filters)
		if localErr != nil {
			tmpErrors = append(tmpErrors, fmt.Errorf("failed to filter resources for GVR '%v': %v", resourceID(gvr), localErr))
			results[sourceIndex] = []map[string]any{}
			continue
		}

		// El índice existe aunque no haya objetos, para que 'sources[0]' sea una lista vacía
		// y no una clave que falta
		results[sourceIndex] = make([]map[string]any, 0, len(filtered))
		for _, resource := range filtered {
			results[sourceIndex] = append(results[sourceIndex], *resource)
		}
	}

	injectedData.SourcesVersion = versionOf(versionParts)

	return results, errors.Join(tmpErrors...)
}

// resolveInlineCelExpressionsRecursive walks filters structure and resolves CEL in all strings
func resolveInlineCelExpressionsRecursive(engines *template.Registry, v reflect.Value, injectedData *template.InjectedData) error {
	if !v.IsValid() || (v.Kind() == reflect.Ptr && v.IsNil()) {
		return nil
	}

	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}

	switch v.Kind() {
	case reflect.String:
		if v.CanSet() {
			resolved, err := engines.Evaluate(template.EnginePlainWithCel, v.String(), injectedData)
			if err != nil {
				return err
			}
			v.SetString(resolved)
		}

	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			if err := resolveInlineCelExpressionsRecursive(engines, v.Index(i), injectedData); err != nil {
				return err
			}
		}

	case reflect.Map:
		for iter := v.MapRange(); iter.Next(); {
			if iter.Value().Kind() == reflect.String {
				resolved, err := engines.Evaluate(template.EnginePlainWithCel, iter.Value().String(), injectedData)
				if err != nil {
					return err
				}
				v.SetMapIndex(iter.Key(), reflect.ValueOf(resolved))
			}
		}

	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if err := resolveInlineCelExpressionsRecursive(engines, v.Field(i), injectedData); err != nil {
				return err
			}
		}
	}

	return nil
}

// filterResources keeps the objects of the snapshot that pass the filters
func filterResources(resources []*map[string]any, filters *v1alpha1.FiltersT) ([]*map[string]any, error) {

	filter, err := trigger.CompileFilter(filters)
	if err != nil {
		return nil, err
	}

	kept := make([]*map[string]any, 0, len(resources))
	for _, resource := range resources {
		if filter.MatchesObject(*resource) {
			kept = append(kept, resource)
		}
	}

	return kept, nil
}
