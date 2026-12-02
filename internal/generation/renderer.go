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
	"fmt"

	//
	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/watch"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/common"
	"github.com/admitikcore/admitik/internal/evaluator"
	"github.com/admitikcore/admitik/internal/telemetry"
	"github.com/admitikcore/admitik/internal/template"
)

// Renderer renders the objects a ClusterGenerationPolicy declares for one event.
// It is the only place a generation policy is rendered: the action that writes on events and the
// worker that prunes orphans both go through it
type Renderer struct {
	evaluator *evaluator.Evaluator
	engines   *template.Registry
}

func NewRenderer(policyEvaluator *evaluator.Evaluator, engines *template.Registry) *Renderer {
	return &Renderer{evaluator: policyEvaluator, engines: engines}
}

// Event is what woke a policy up
type Event struct {
	// Type is the event the informer reported
	Type watch.EventType

	// Object is the object the event is about
	Object map[string]any

	// Old is the previous state of Object, only on updates
	Old map[string]any
}

// Object is one object a policy rendered
type Object struct {
	// Entry is the position of the declaration in the policy 'objects' list
	Entry int

	// Value is the rendered object
	Value map[string]any

	// Reference identifies the rendered object
	Reference common.ObjectRef
}

// Result is what rendering one policy over one event produced
type Result struct {
	// Passed is whether the conditions of the policy were met
	Passed bool

	// Objects are the rendered objects, in declaration order. Empty when the policy did not pass
	// or when rendering failed
	Objects []Object

	// Sources is how many objects the policy injected from its sources
	Sources int

	// Reason says why nothing was rendered, when nothing was rendered
	Reason telemetry.Reason

	// Err stops the render: a template that fails, or that produces something which is not an
	// object. Nothing is written in that case
	Err error

	// SourcesErr is what could not be read from the sources. The objects are rendered anyway,
	// with the sources that were available
	SourcesErr error
}

// Render evaluates the policy over the event and renders every object it declares.
// Rendering stops at the first declaration that fails, because a template can write 'vars' that
// the next one reads and a half rendered policy would be written as it is
func (r *Renderer) Render(policy *v1alpha1.ClusterGenerationPolicy, event Event) Result {

	data := template.NewInjectedData()
	data.Operation = common.GetNormalizedOperation(event.Type)
	data.Object = event.Object
	data.OldObject = event.Old

	prepared := r.evaluator.Prepare(evaluator.Request{
		Policy:     policy,
		Conditions: policy.Spec.Conditions,
	}, data)

	result := Result{Sources: countSources(data), SourcesErr: prepared.Err}

	if !prepared.Passed {
		result.Reason = telemetry.ReasonConditions
		if prepared.Err != nil {
			result.Reason = prepared.Reason
		}

		return result
	}

	result.Passed = true

	for entry, declaration := range policy.Spec.DeclaredObjects() {

		rendered, err := r.engines.Evaluate(
			declaration.Definition.Engine, declaration.Definition.Template, data)
		if err != nil {
			result.Objects = nil
			result.Reason = telemetry.ReasonTemplate
			result.Err = fmt.Errorf("error rendering objects[%d] of '%s': %w", entry, policy.Name, err)
			return result
		}

		value := map[string]any{}
		if err = yaml.Unmarshal([]byte(rendered), &value); err != nil {
			result.Objects = nil
			result.Reason = telemetry.ReasonTemplate
			result.Err = fmt.Errorf("error decoding objects[%d] of '%s': %w", entry, policy.Name, err)
			return result
		}

		result.Objects = append(result.Objects, Object{
			Entry:     entry,
			Value:     value,
			Reference: common.ObjectRefOfObject(value),
		})
	}

	return result
}

// countSources returns how many objects the policy injected from its sources
func countSources(data *template.InjectedData) int {

	total := 0
	for _, objects := range data.Sources {
		total += len(objects)
	}

	return total
}
