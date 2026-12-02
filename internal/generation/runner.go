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
	"time"

	//
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	//
	"github.com/admitikcore/admitik/internal/telemetry"
)

// Runner prunes the orphans of the generation policies every interval. It asks for leader
// election, so only the elected replica deletes anything
type Runner struct {
	// Interval between prune passes
	Interval time.Duration

	// Reconciler compares what each policy wants with what it wrote
	Reconciler *Reconciler

	// Metrics publishes what the passes delete
	Metrics *telemetry.Recorder
}

var _ manager.LeaderElectionRunnable = Runner{}

// NeedLeaderElection implements manager.LeaderElectionRunnable
func (r Runner) NeedLeaderElection() bool {
	return true
}

// Start prunes once and then every interval until the manager stops
func (r Runner) Start(ctx context.Context) error {

	logger := log.FromContext(ctx).WithValues("task", pruneTaskName)
	logger.Info("Starting the generation prune", "interval", r.Interval.String())

	r.prune(ctx)

	ticker := time.NewTicker(r.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			logger.Info("Stopping the generation prune")
			return nil
		case <-ticker.C:
			r.prune(ctx)
		}
	}
}

const pruneTaskName = "generation-prune"

// prune runs one pass over every policy and publishes what it did
func (r Runner) prune(ctx context.Context) {

	logger := log.FromContext(ctx).WithValues("task", pruneTaskName)

	started := time.Now()

	reports, err := r.Reconciler.ReconcileAll(ctx)
	if err != nil {
		// The policies that could not be reconciled deleted nothing, so their objects are still
		// there for the next pass
		logger.Error(err, "Failed pruning the orphans of some generation policies")
	}

	deleted := 0
	for _, report := range reports {

		deleted += report.Deleted
		r.Metrics.Prune(report.Policy, report.Deleted, report.Duration)

		logger.V(1).Info("Generation policy reconciled",
			"policy", report.Policy,
			"wanted", report.Wanted,
			"existing", report.Existing,
			"deleted", report.Deleted,
			"duration", report.Duration.String())
	}

	logger.V(1).Info("Generation prune finished",
		"policies", len(reports),
		"deleted", deleted,
		"duration", time.Since(started).String())
}
