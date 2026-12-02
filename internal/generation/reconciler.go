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
	"context"
	"errors"
	"fmt"
	"time"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/cascade"
	"github.com/admitikcore/admitik/internal/policystore"
)

// PolicyKind is the kind of the policy that writes the objects this package reconciles
const PolicyKind = "ClusterGenerationPolicy"

// DesiredSet computes the objects a policy wants right now. Desired implements it
type DesiredSet interface {
	For(policy *v1alpha1.ClusterGenerationPolicy) (Set, error)
}

// Reaper lists and deletes the objects a policy wrote. cascade.Reaper implements it
type Reaper interface {
	ListByPolicy(ctx context.Context, policyKind string) (map[string][]cascade.Object, error)
	Delete(ctx context.Context, objects []cascade.Object) (int, error)
}

// Reconciler deletes the objects a policy generated and no longer generates
type Reconciler struct {
	Policies *policystore.PolicyStore[*v1alpha1.ClusterGenerationPolicy]
	Desired  DesiredSet
	Reaper   Reaper
}

// Report is what one pass over one policy did
type Report struct {
	Policy   string
	Wanted   int
	Existing int
	Deleted  int
	Duration time.Duration
}

// ReconcileAll prunes the orphans of every policy. The labelled objects of the whole kind are
// listed once, then each policy compares them with what it wants
func (r *Reconciler) ReconcileAll(ctx context.Context) ([]Report, error) {

	policies := r.Policies.GetPolicies()

	pruning := []*v1alpha1.ClusterGenerationPolicy{}
	for _, policy := range policies {
		if policy.Spec.PruneOrphans {
			pruning = append(pruning, policy)
		}
	}

	if len(pruning) == 0 {
		return []Report{}, nil
	}

	// One sweep for every policy of the pass. When it fails nothing is deleted for anybody: an
	// empty list would make everything look like an orphan
	existing, err := r.Reaper.ListByPolicy(ctx, PolicyKind)
	if err != nil {
		return reportsOf(pruning), err
	}

	reports := []Report{}
	var reconcileErrors []error

	for _, policy := range pruning {

		report, reconcileErr := r.prune(ctx, policy, existing[policy.Name])
		if reconcileErr != nil {
			reconcileErrors = append(reconcileErrors, fmt.Errorf("%s: %w", policy.Name, reconcileErr))
		}

		reports = append(reports, report)
	}

	return reports, errors.Join(reconcileErrors...)
}

// prune deletes the objects the policy wrote and does not want anymore. Nothing is deleted when
// what it wants cannot be computed: a partial view would make everything look like an orphan
func (r *Reconciler) prune(
	ctx context.Context, policy *v1alpha1.ClusterGenerationPolicy, existing []cascade.Object,
) (Report, error) {

	started := time.Now()
	report := Report{Policy: policy.Name, Existing: len(existing)}

	wanted, err := r.Desired.For(policy)
	if err != nil {
		report.Duration = time.Since(started)
		return report, err
	}
	report.Wanted = len(wanted)

	orphans := []cascade.Object{}
	for _, object := range existing {
		if wanted.Contains(object.Reference) {
			continue
		}

		orphans = append(orphans, object)
	}

	report.Deleted, err = r.Reaper.Delete(ctx, orphans)
	report.Duration = time.Since(started)

	return report, err
}

// reportsOf returns one report per policy, so the pass reports the policies it could not reach
func reportsOf(policies []*v1alpha1.ClusterGenerationPolicy) []Report {

	reports := make([]Report, 0, len(policies))
	for _, policy := range policies {
		reports = append(reports, Report{Policy: policy.Name})
	}

	return reports
}
