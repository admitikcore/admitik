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
	List(ctx context.Context, policyKind, policyName string) ([]cascade.Object, error)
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

// Reconcile prunes the orphans of one policy: the objects it wrote that it does not want anymore.
// It does nothing when the policy did not ask for it.
//
// Nothing is deleted when the objects the policy watches cannot be read: a partial view of them
// would make everything it wrote look like an orphan
func (r *Reconciler) Reconcile(ctx context.Context, policy *v1alpha1.ClusterGenerationPolicy) (Report, error) {

	started := time.Now()
	report := Report{Policy: policy.Name}

	if !policy.Spec.PruneOrphans {
		return report, nil
	}

	wanted, err := r.Desired.For(policy)
	if err != nil {
		report.Duration = time.Since(started)
		return report, err
	}
	report.Wanted = len(wanted)

	existing, err := r.Reaper.List(ctx, PolicyKind, policy.Name)
	if err != nil {
		report.Duration = time.Since(started)
		return report, err
	}
	report.Existing = len(existing)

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

// ReconcileAll prunes the orphans of every policy, one after another
func (r *Reconciler) ReconcileAll(ctx context.Context) ([]Report, error) {

	reports := []Report{}
	var reconcileErrors []error

	for _, policy := range r.Policies.GetPolicies() {

		report, err := r.Reconcile(ctx, policy)
		if err != nil {
			reconcileErrors = append(reconcileErrors, fmt.Errorf("%s: %w", policy.Name, err))
		}

		reports = append(reports, report)
	}

	return reports, errors.Join(reconcileErrors...)
}
