/*
 *  Copyright 2025 Gravitational, Inc
 *
 *  Licensed under the Apache License, Version 2.0 (the "License");
 *  you may not use this file except in compliance with the License.
 *  You may obtain a copy of the License at
 *
 *      http://www.apache.org/licenses/LICENSE-2.0
 *
 *  Unless required by applicable law or agreed to in writing, software
 *  distributed under the License is distributed on an "AS IS" BASIS,
 *  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 *  See the License for the specific language governing permissions and
 *  limitations under the License.
 */

package service

import (
	"context"
	"path"
	"slices"

	"github.com/gravitational/shared-workflows/libs/github"
	"github.com/gravitational/shared-workflows/tools/approval-service/internal/config"
	"github.com/gravitational/shared-workflows/tools/approval-service/internal/eventsources/githubevents"
)

// temporalDispatched reports whether the release worker started run and its
// current attempt. A human can't act as that GitHub App.
func temporalDispatched(cfg *config.Temporal, run github.WorkflowRunInfo) bool {
	return run.Requester == cfg.Dispatcher &&
		run.TriggeringActor == cfg.Dispatcher &&
		run.Event == "workflow_dispatch" &&
		slices.Contains(cfg.WorkflowFiles, path.Base(run.Path))
}

// handleTemporalRun approves e's run, without an access request, if the
// release worker dispatched it. It reports whether it handled e.
func (w *ReleaseService) handleTemporalRun(ctx context.Context, e githubevents.DeploymentReviewEvent) bool {
	if w.temporal == nil {
		return false
	}
	log := w.log.With("event", e)
	run, err := w.githubClient.GetWorkflowRunInfo(ctx, e.Organization, e.Repository, e.WorkflowID)
	if err != nil {
		// Unknown whether a release dispatched it; the reconcile loop retries.
		log.Error("Getting workflow run to check for a Temporal release", "error", err)
		return true
	}
	if !temporalDispatched(w.temporal, run) {
		return false
	}

	err = w.githubClient.ReviewDeploymentProtectionRule(ctx, e.Organization, e.Repository, github.ReviewDeploymentProtectionRuleInfo{
		RunID:           e.WorkflowID,
		State:           github.PendingDeploymentApprovalStateApproved,
		EnvironmentName: e.Environment,
		Comment:         "Approved: dispatched by the release worker's GitHub App.",
	})
	if err != nil {
		log.Error("Approving Temporal release run", "error", err)
		return true
	}
	log.Info("Approved Temporal release run")
	return true
}
