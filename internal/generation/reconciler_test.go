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

	//
	"github.com/admitikcore/admitik/api/v1alpha1"
	"github.com/admitikcore/admitik/internal/cascade"
	"github.com/admitikcore/admitik/internal/generation"
	"github.com/admitikcore/admitik/internal/policystore"
)

// spyReaper is the cluster side of the comparison
type spyReaper struct {
	existing []cascade.Object
	deleted  []cascade.Object

	listErr   error
	deleteErr error
}

func (s *spyReaper) List(_ context.Context, _, _ string) ([]cascade.Object, error) {
	return s.existing, s.listErr
}

func (s *spyReaper) Delete(_ context.Context, objects []cascade.Object) (int, error) {
	s.deleted = append(s.deleted, objects...)
	return len(objects), s.deleteErr
}

// fixedDesired is the policy side of the comparison
type fixedDesired struct {
	wanted generation.Set
	err    error
}

func (f fixedDesired) For(*v1alpha1.ClusterGenerationPolicy) (generation.Set, error) {
	return f.wanted, f.err
}

func generatedObject(name string) cascade.Object {
	return cascade.Object{Reference: referenceOf("ResourceQuota", "demo", name)}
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
	reaper := &spyReaper{existing: []cascade.Object{
		generatedObject("wanted"),
		generatedObject("orphan"),
	}}
	desired := fixedDesired{wanted: generation.Set{
		referenceOf("ResourceQuota", "demo", "wanted"): {},
	}}

	report, err := reconcilerWith(t, desired, reaper, pruningPolicy()).
		Reconcile(context.Background(), pruningPolicy())

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if report.Wanted != 1 || report.Existing != 2 || report.Deleted != 1 {
		t.Errorf("got %+v, expected 1 wanted, 2 existing and 1 deleted", report)
	}
	if len(reaper.deleted) != 1 || reaper.deleted[0].Reference.Name != "orphan" {
		t.Errorf("got %v, expected only the orphan to be deleted", reaper.deleted)
	}
}

func TestReconcileDoesNothingWhenThePolicyDidNotAskForIt(t *testing.T) {
	reaper := &spyReaper{existing: []cascade.Object{generatedObject("orphan")}}

	// The same policy, without 'pruneOrphans'
	report, err := reconcilerWith(t, fixedDesired{}, reaper, policy(quota)).
		Reconcile(context.Background(), policy(quota))

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if report.Deleted != 0 || len(reaper.deleted) != 0 {
		t.Errorf("got %+v and %v deleted, expected nothing", report, reaper.deleted)
	}
}

func TestReconcileDeletesNothingWhenTheWantedSetCannotBeComputed(t *testing.T) {
	// The canary: an empty wanted set would delete everything the policy ever wrote
	reaper := &spyReaper{existing: []cascade.Object{
		generatedObject("still-wanted"),
		generatedObject("also-wanted"),
	}}
	desired := fixedDesired{err: errors.New("the watch is not ready")}

	report, err := reconcilerWith(t, desired, reaper, pruningPolicy()).
		Reconcile(context.Background(), pruningPolicy())

	if err == nil {
		t.Fatal("expected the failure to be reported")
	}
	if len(reaper.deleted) != 0 {
		t.Errorf("got %v deleted, expected nothing", reaper.deleted)
	}
	if report.Deleted != 0 {
		t.Errorf("got %+v, expected nothing deleted", report)
	}
}

func TestReconcileDeletesNothingWhenTheClusterCannotBeListed(t *testing.T) {
	reaper := &spyReaper{listErr: errors.New("no discovery")}
	desired := fixedDesired{wanted: generation.Set{}}

	_, err := reconcilerWith(t, desired, reaper, pruningPolicy()).
		Reconcile(context.Background(), pruningPolicy())

	if err == nil {
		t.Fatal("expected the failure to be reported")
	}
	if len(reaper.deleted) != 0 {
		t.Errorf("got %v deleted, expected nothing", reaper.deleted)
	}
}

func TestReconcileAllReportsWhatEachPolicyDid(t *testing.T) {
	reaper := &spyReaper{existing: []cascade.Object{generatedObject("orphan")}}
	desired := fixedDesired{wanted: generation.Set{}}

	pruning := pruningPolicy()
	keeping := policy(quota)
	keeping.Name = "keeping"

	reports, err := reconcilerWith(t, desired, reaper, pruning, keeping).
		ReconcileAll(context.Background())

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(reports) != 2 {
		t.Fatalf("got %d reports, expected one per policy", len(reports))
	}

	// Both policies share the same object in the store, and only one asks for the prune
	deleted := 0
	for _, report := range reports {
		deleted += report.Deleted
	}
	if deleted != 1 {
		t.Errorf("got %d objects deleted, expected one", deleted)
	}
}

func TestReconcileAllNamesThePolicyItCouldNotReconcile(t *testing.T) {
	reaper := &spyReaper{}
	desired := fixedDesired{err: errors.New("the watch is not ready")}

	pruning := pruningPolicy()

	_, err := reconcilerWith(t, desired, reaper, pruning).ReconcileAll(context.Background())

	if err == nil {
		t.Fatal("expected the failure to be reported")
	}
	if !strings.Contains(err.Error(), pruning.Name) {
		t.Errorf("got %q, expected the error to name the policy", err)
	}
}
