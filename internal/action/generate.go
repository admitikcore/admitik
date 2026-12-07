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

package action

import (
	"context"
	"fmt"
	"strings"
	"time"

	//
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/log"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	admissionregv1 "k8s.io/api/admissionregistration/v1"

	//
	"github.com/admitikcore/admitik/internal/common"
	"github.com/admitikcore/admitik/internal/generation"
	"github.com/admitikcore/admitik/internal/informer"
	"github.com/admitikcore/admitik/internal/kubeapply"
	"github.com/admitikcore/admitik/internal/policystore"
	"github.com/admitikcore/admitik/internal/telemetry"
	"github.com/admitikcore/admitik/internal/trigger"
)

// operationsWithoutDeclaration are the ones that wake a policy up when its trigger declares none
var operationsWithoutDeclaration = []admissionregv1.OperationType{
	admissionregv1.Create,
	admissionregv1.Update,
}

const (
	// GenerationPolicyKind is written on the generated objects as their origin
	GenerationPolicyKind = "ClusterGenerationPolicy"
)

// Generate writes the objects a ClusterGenerationPolicy renders for an event
type Generate struct {
	dependencies GenerateDependencies
}

type GenerateDependencies struct {
	Policies *policystore.PolicyStore[*v1alpha1.ClusterGenerationPolicy]
	Renderer *generation.Renderer
	Writer   *kubeapply.Writer

	// Triggers keeps the compiled filters of the policies, so an event does not build them again
	Triggers *trigger.Cache

	Metrics *telemetry.Recorder
}

func NewGenerate(dependencies GenerateDependencies) *Generate {
	return &Generate{dependencies: dependencies}
}

// Process renders the objects of every policy that watches the event and writes them
func (g *Generate) Process(
	ctx context.Context, resourceType string, eventType watch.EventType, object ...map[string]any) {

	logger := log.FromContext(ctx)
	operation := common.GetNormalizedOperation(eventType)
	resource := watchedResourceLabel(resourceType)

	scope, err := informer.ParseScope(resourceType)
	if err != nil {
		logger.Error(err, "the event of a watch cannot be dispatched")
		return
	}

	// Two triggers of the same policy can be watched by different scopes, and both can hold the
	// same object: the policy runs once per event
	handled := map[string]struct{}{}

	for _, policy := range g.dependencies.Policies.Store.GetResources(resourceType) {

		if _, done := handled[policy.GetUniqueIdentifier()]; done {
			continue
		}
		handled[policy.GetUniqueIdentifier()] = struct{}{}

		filters, compileErr := g.dependencies.Triggers.Compile(
			policy.Name, policy.ResourceVersion, policy.Spec.Triggers.Resources)

		if compileErr != nil {
			logger.Error(compileErr, "the filters of a trigger cannot be compiled", "policy", policy.Name)
			continue
		}

		if !filters.Accepts(scope, operation, object[0], operationsWithoutDeclaration) {
			continue
		}

		started := time.Now()

		generated := g.generate(ctx, policy, operation, eventType, object)

		for _, line := range generated.lines {

			extra := []any{"duration", time.Since(started).String()}
			extra = append(extra, triggerField(line, common.ObjectRefOfObject(object[0]))...)

			telemetry.LogDecision(logger, line, extra...)

			g.dependencies.Metrics.Decision(telemetry.Decision{
				Kind:      telemetry.KindGenerate,
				Policy:    policy.Name,
				Operation: operation,
				Resource:  resource,
				Outcome:   line.Result,
				Reason:    line.Reason,
			})
		}

		g.dependencies.Metrics.Evaluation(
			telemetry.KindGenerate, policy.Name, time.Since(started), generated.sources)
	}
}

// generated is what one policy did with one event: one decision line per object, and how many
// objects the policy injected from its sources
type generated struct {
	lines   []telemetry.DecisionLine
	sources int
}

// generate renders the objects of one policy and writes them, in declaration order
func (g *Generate) generate(
	ctx context.Context,
	policy *v1alpha1.ClusterGenerationPolicy,
	operation string,
	eventType watch.EventType,
	object []map[string]any,
) generated {

	// The object that triggered the policy, until something is written
	trigger := common.ObjectRefOfObject(object[0])

	// Nothing is generated for an object that is gone or going away: what it produced is reaped
	// by the orphan prune, not rewritten. A namespace being deleted still reports updates
	if operation == common.NormalizedOperationDelete || generation.BeingDeleted(object[0]) {
		return generated{lines: []telemetry.DecisionLine{{
			Policy:    policy.Name,
			Kind:      telemetry.KindGenerate,
			Object:    trigger,
			Operation: operation,
			Result:    telemetry.OutcomeSkipped,
			Reason:    telemetry.ReasonNone,
			Message:   "the object that triggered the policy is gone",
		}}}
	}

	event := generation.Event{Type: eventType, Object: object[0]}
	if operation == common.NormalizedOperationUpdate && len(object) > 1 {
		event.Old = object[1]
	}

	rendered := g.dependencies.Renderer.Render(policy, event)

	// The line is about the object that triggered the policy, until something is written
	decision := telemetry.DecisionLine{
		Policy:    policy.Name,
		Kind:      telemetry.KindGenerate,
		Object:    trigger,
		Operation: operation,
	}

	if !rendered.Passed {
		decision.Result = telemetry.OutcomeSkipped
		decision.Reason = rendered.Reason

		return generated{lines: []telemetry.DecisionLine{decision}, sources: rendered.Sources}
	}

	// Nothing is written when one of the declarations cannot be rendered: the entries after it
	// may read the 'vars' it would have set
	if rendered.Err != nil {
		decision.Result = telemetry.OutcomeFailed
		decision.Reason = rendered.Reason
		decision.Err = rendered.Err

		return generated{lines: []telemetry.DecisionLine{decision}, sources: rendered.Sources}
	}

	result := generated{sources: rendered.Sources}

	for _, renderedObject := range rendered.Objects {

		// From here the line is about the object that was rendered. The trigger goes in its own
		// field, added when the line is written
		line := decision
		line.Object = renderedObject.Reference

		outcome, err := g.dependencies.Writer.Apply(ctx, kubeapply.Options{
			PolicyName: policy.Name,
			PolicyKind: GenerationPolicyKind,
			Overwrite:  policy.Spec.OverwriteExisting,
		}, renderedObject.Value)

		switch {
		case err != nil:
			line.Result = telemetry.OutcomeFailed
			line.Reason = telemetry.ReasonApply
			line.Err = fmt.Errorf("objects[%d]: error writing the object of '%s': %w",
				renderedObject.Entry, policy.Name, err)
		case outcome.Existing:
			line.Result = telemetry.OutcomeSkipped
			line.Reason = telemetry.ReasonNone
			line.Message = "the object exists and 'overwriteExisting' is disabled"
		default:
			line.Result = telemetry.OutcomeGenerated
			line.Reason = telemetry.ReasonNone
		}

		result.lines = append(result.lines, line)
	}

	return result
}

// triggerField names the object that woke the policy up, and only when it is not the object the
// policy acted on. A cleanup policy removes the object that triggered it, so there is nothing to
// tell apart
func triggerField(line telemetry.DecisionLine, trigger common.ObjectRef) []any {

	if line.Object == trigger {
		return nil
	}

	return []any{telemetry.FieldTrigger, trigger}
}

// watchedResourceLabel formats the watched resource, expressed as
// {group}/{version}/{resource}/{namespace}/{name}, as the value of the 'resource' metric label
func watchedResourceLabel(watched string) string {

	parts := strings.Split(watched, "/")
	if len(parts) < 3 {
		return watched
	}

	return common.ResourceLabel(parts[0], parts[1], parts[2])
}
