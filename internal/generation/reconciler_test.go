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

package generation_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/cascade"
	"github.com/admitikcore/admitik/internal/generation"
	"github.com/admitikcore/admitik/internal/policystore"
)

// spyReaper is the cluster side of the comparison
type spyReaper struct {
	existing map[string][]cascade.Object
	deleted  []cascade.Object

	listErr   error
	deleteErr error
}

func (s *spyReaper) ListByPolicy(_ context.Context, _ string) (map[string][]cascade.Object, error) {
	return s.existing, s.listErr
}

func (s *spyReaper) Delete(_ context.Context, objects []cascade.Object) (int, error) {
	s.deleted = append(s.deleted, objects...)
	return len(objects), s.deleteErr
}

// fixedDesired is the policy side of the comparison. When the name of a policy is in 'broken',
// the wanted set of that policy cannot be computed
type fixedDesired struct {
	wanted generation.Set
	broken map[string]bool
}

func (f fixedDesired) For(policy *v1alpha1.ClusterGenerationPolicy) (generation.Set, error) {
	if f.broken[policy.Name] {
		return nil, errors.New("the watch is not ready")
	}

	return f.wanted, nil
}

func generatedObject(policyName, name string) cascade.Object {
	return cascade.Object{
		PolicyName: policyName,
		Reference:  referenceOf("ResourceQuota", "demo", name),
	}
}

func reconcilerWith(t *testing.T, desired generation.DesiredSet, reaper generation.Reaper,
	policies ...*v1alpha1.ClusterGenerationPolicy) *generation.Reconciler {
	t.Helper()

	store := policystore.NewPolicyStore[*v1alpha1.ClusterGenerationPolicy]()
	for _, policy := range policies {
		store.Store.AddOrUpdateResource("/v1/namespaces//", policy)
	}

	return &generation.Reconciler{Policies: store, Desired: desired, Reaper: reaper}
}

func pruningPolicy() *v1alpha1.ClusterGenerationPolicy {
	policy := policy(quota)
	policy.Spec.PruneOrphans = true

	return policy
}

func TestReconcileDeletesOnlyTheObjectsThePolicyNoLongerWants(t *testing.T) {
	reaper := &spyReaper{existing: map[string][]cascade.Object{
		"namespace-baseline": {
			generatedObject("namespace-baseline", "wanted"),
			generatedObject("namespace-baseline", "orphan"),
		},
		"another-policy": {
			generatedObject("another-policy", "not-ours"),
		},
	}}
	desired := fixedDesired{wanted: generation.Set{
		referenceOf("ResourceQuota", "demo", "wanted"): {},
	}}

	reports, err := reconcilerWith(t, desired, reaper, pruningPolicy()).ReconcileAll(context.Background())

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(reports) != 1 {
		t.Fatalf("got %d reports, expected one", len(reports))
	}
	if reports[0].Wanted != 1 || reports[0].Existing != 2 || reports[0].Deleted != 1 {
		t.Errorf("got %+v, expected 1 wanted, 2 existing and 1 deleted", reports[0])
	}

	// The objects of another policy are not even looked at
	if len(reaper.deleted) != 1 || reaper.deleted[0].Reference.Name != "orphan" {
		t.Errorf("got %v, expected only the orphan to be deleted", reaper.deleted)
	}
}

func TestReconcileDoesNothingWhenThePolicyDidNotAskForIt(t *testing.T) {
	reaper := &spyReaper{existing: map[string][]cascade.Object{
		"namespace-baseline": {generatedObject("namespace-baseline", "orphan")},
	}}

	// The same policy, without 'pruneOrphans'
	reports, err := reconcilerWith(t, fixedDesired{}, reaper, policy(quota)).
		ReconcileAll(context.Background())

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(reports) != 0 {
		t.Errorf("got %+v, expected no report: the policy does not prune", reports)
	}
	if len(reaper.deleted) != 0 {
		t.Errorf("got %v deleted, expected nothing", reaper.deleted)
	}
}

func TestReconcileDeletesNothingWhenTheWantedSetCannotBeComputed(t *testing.T) {
	// The canary: an empty wanted set would delete everything the policy ever wrote
	reaper := &spyReaper{existing: map[string][]cascade.Object{
		"namespace-baseline": {
			generatedObject("namespace-baseline", "still-wanted"),
			generatedObject("namespace-baseline", "also-wanted"),
		},
	}}
	desired := fixedDesired{broken: map[string]bool{"namespace-baseline": true}}

	report, err := reconcilerWith(t, desired, reaper, pruningPolicy()).
		ReconcileAll(context.Background())

	if err == nil {
		t.Fatal("expected the failure to be reported")
	}
	if len(reaper.deleted) != 0 {
		t.Errorf("got %v deleted, expected nothing", reaper.deleted)
	}
	if len(report) != 1 || report[0].Deleted != 0 {
		t.Errorf("got %+v, expected nothing deleted", report)
	}
}

func TestReconcileDeletesNothingWhenTheClusterCannotBeListed(t *testing.T) {
	reaper := &spyReaper{listErr: errors.New("no discovery")}
	desired := fixedDesired{wanted: generation.Set{}}

	_, err := reconcilerWith(t, desired, reaper, pruningPolicy()).
		ReconcileAll(context.Background())

	if err == nil {
		t.Fatal("expected the failure to be reported")
	}
	if len(reaper.deleted) != 0 {
		t.Errorf("got %v deleted, expected nothing", reaper.deleted)
	}
}

func TestReconcileDeletesWhatItCouldListEvenWhenOneTypeFails(t *testing.T) {
	reaper := &spyReaper{
		existing: map[string][]cascade.Object{
			"namespace-baseline": {generatedObject("namespace-baseline", "orphan")},
		},
		listErr: errors.New("the apiserver of the type is down"),
	}

	reports, err := reconcilerWith(t, fixedDesired{wanted: generation.Set{}}, reaper, pruningPolicy()).
		ReconcileAll(context.Background())

	if err == nil {
		t.Error("expected the failure to be reported, so it is visible")
	}
	if len(reaper.deleted) != 1 {
		t.Errorf("got %v deleted, expected the orphan that could be listed", reaper.deleted)
	}
	if len(reports) != 1 || reports[0].Deleted != 1 {
		t.Errorf("got %+v, expected one report with one object deleted", reports)
	}
}

func TestReconcileAllPrunesEveryPolicyThatAsksForIt(t *testing.T) {
	pruning := pruningPolicy()

	keeping := policy(quota)
	keeping.Name = "keeping"

	reaper := &spyReaper{existing: map[string][]cascade.Object{
		"namespace-baseline": {generatedObject("namespace-baseline", "orphan")},
		"keeping":            {generatedObject("keeping", "still-there")},
	}}

	reports, err := reconcilerWith(t, fixedDesired{wanted: generation.Set{}}, reaper, pruning, keeping).
		ReconcileAll(context.Background())

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(reports) != 1 || reports[0].Policy != pruning.Name {
		t.Fatalf("got %+v, expected a report for %s only", reports, pruning.Name)
	}

	if len(reaper.deleted) != 1 || reaper.deleted[0].Reference.Name != "orphan" {
		t.Errorf("got %v, expected only the orphan of the pruning policy", reaper.deleted)
	}
}

func TestReconcileAllNamesThePolicyItCouldNotReconcile(t *testing.T) {
	pruning := pruningPolicy()
	desired := fixedDesired{broken: map[string]bool{pruning.Name: true}}

	_, err := reconcilerWith(t, desired, &spyReaper{}, pruning).ReconcileAll(context.Background())

	if err == nil {
		t.Fatal("expected the failure to be reported")
	}
	if !strings.Contains(err.Error(), pruning.Name) {
		t.Errorf("got %q, expected the error to name the policy", err)
	}
}

func TestReconcileAllDoesNothingWhenNoPolicyPrunes(t *testing.T) {
	reaper := &spyReaper{}

	reports, err := reconcilerWith(t, fixedDesired{}, reaper, policy(quota)).
		ReconcileAll(context.Background())

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(reports) != 0 {
		t.Errorf("got %+v, expected no report", reports)
	}
}
