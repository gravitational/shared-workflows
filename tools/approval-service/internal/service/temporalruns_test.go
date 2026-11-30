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
	"log/slog"
	"testing"

	"github.com/gravitational/shared-workflows/libs/github"
	"github.com/gravitational/shared-workflows/tools/approval-service/internal/config"
	"github.com/gravitational/shared-workflows/tools/approval-service/internal/eventsources/githubevents"
	"github.com/gravitational/teleport/api/types"
	"github.com/stretchr/testify/require"
)

const (
	releaseBot = "example-release[bot]"
	releaseRun = int64(30433642)
)

// releaseRunInfo is a run the release worker dispatched.
func releaseRunInfo() github.WorkflowRunInfo {
	return github.WorkflowRunInfo{
		WorkflowID:      releaseRun,
		Requester:       releaseBot,
		TriggeringActor: releaseBot,
		Event:           "workflow_dispatch",
		Path:            ".github/workflows/build.yaml",
	}
}

func newTemporalService(t *testing.T, tele *fakeTeleportClient, gh *fakeGitHubClient) *ReleaseService {
	t.Helper()
	svc, err := NewReleaseService(
		config.Root{
			ApprovalService: config.ApprovalService{
				Teleport: config.Teleport{User: testTeleportUser},
				Temporal: &config.Temporal{
					Dispatcher:    releaseBot,
					WorkflowFiles: []string{"build.yaml", "publish.yaml"},
				},
			},
			EventSources: config.EventSources{GitHub: config.GitHubSource{
				Org:          testOrg,
				Repo:         testRepo,
				Environments: []config.GitHubEnvironment{{Name: "build-prod", TeleportRole: "gha-env-build-prod"}},
			}},
		},
		tele, gh,
		WithLogger(slog.Default()),
	)
	require.NoError(t, err)
	return svc
}

func releaseRunEvent() githubevents.DeploymentReviewEvent {
	return githubevents.DeploymentReviewEvent{
		WorkflowID:   releaseRun,
		Environment:  "build-prod",
		Organization: testOrg,
		Repository:   testRepo,
	}
}

func accessRequests(t *testing.T, tele *fakeTeleportClient) []types.AccessRequest {
	t.Helper()
	reqs, err := tele.GetAccessRequests(t.Context(), types.AccessRequestFilter{})
	require.NoError(t, err)
	return reqs
}

func TestTemporalRunApproved(t *testing.T) {
	tele := newFakeTeleportClient(nil)
	gh := newFakeGitHubClient()
	gh.runs = map[int64]github.WorkflowRunInfo{releaseRun: releaseRunInfo()}
	svc := newTemporalService(t, tele, gh)

	svc.onDeploymentReviewEventReceived(t.Context(), releaseRunEvent())

	require.Empty(t, accessRequests(t, tele), "a release's run must never get an access request")
	approved, err := gh.isRunApproved(testOrg, testRepo, releaseRun)
	require.NoError(t, err)
	require.True(t, approved)
}

func TestTemporalRunsOthersGetAccessRequests(t *testing.T) {
	tests := []struct {
		name string
		edit func(*github.WorkflowRunInfo)
	}{
		{"dispatched by a person", func(r *github.WorkflowRunInfo) { r.Requester, r.TriggeringActor = "octocat", "octocat" }},
		{"re-run by a person", func(r *github.WorkflowRunInfo) { r.TriggeringActor = "octocat" }},
		{"workflow the release doesn't dispatch", func(r *github.WorkflowRunInfo) { r.Path = ".github/workflows/lint.yaml" }},
		{"not a dispatch", func(r *github.WorkflowRunInfo) { r.Event = "push" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tele := newFakeTeleportClient(nil)
			gh := newFakeGitHubClient()
			run := releaseRunInfo()
			tt.edit(&run)
			gh.runs = map[int64]github.WorkflowRunInfo{releaseRun: run}
			svc := newTemporalService(t, tele, gh)

			svc.onDeploymentReviewEventReceived(t.Context(), releaseRunEvent())

			reqs := accessRequests(t, tele)
			require.Len(t, reqs, 1)
			require.Equal(t, []string{"gha-env-build-prod"}, reqs[0].GetRoles())
			_, err := gh.isRunApproved(testOrg, testRepo, releaseRun)
			require.Error(t, err, "the run must wait for its access request")
		})
	}
}
