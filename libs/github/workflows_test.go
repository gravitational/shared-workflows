package github

import (
	"net/http"
	"testing"

	go_github "github.com/google/go-github/v84/github"
)

func TestWorkflowDispatch(t *testing.T) {
	tests := []struct {
		name           string
		workflowName   string
		ref            string
		inputs         map[string]any
		mockResponse   string
		mockStatus     int
		wantError      bool
		wantWorkflowID int64
	}{
		{
			name:           "happy path",
			workflowName:   "test-workflow.yml",
			ref:            "main",
			inputs:         map[string]any{"dog": "cat"},
			mockResponse:   "dispatch-workflow.json",
			mockStatus:     http.StatusOK,
			wantError:      false,
			wantWorkflowID: 22638542196,
		},
		{
			name:         "missing workflow name",
			workflowName: "",
			ref:          "main",
			wantError:    true,
		},
		{
			name:         "missing ref",
			workflowName: "test-workflow.yml",
			ref:          "",
			wantError:    true,
		},
		{
			name:         "API error",
			workflowName: "test-workflow.yml",
			ref:          "main",
			mockStatus:   http.StatusInternalServerError,
			wantError:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/repos/{owner}/{repo}/actions/workflows/{workflow_id}/dispatches", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("expected POST request, got %s", r.Method)
				}
				if tt.mockStatus != http.StatusOK {
					w.WriteHeader(tt.mockStatus)
					return
				}
				if err := respondWithJSONTestdata(w, tt.mockResponse); err != nil {
					t.Errorf("responding with testdata %q: %v", tt.mockResponse, err)
				}
			})

			client, closer := newFakeClient(mux)
			t.Cleanup(closer)

			ctx := t.Context()
			result, err := client.WorkflowDispatch(ctx, "gravitational", "example-repo", WorkflowDispatchRequest{
				WorkflowName: tt.workflowName,
				Ref:          tt.ref,
				Inputs:       tt.inputs,
			})

			if tt.wantError {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
			} else {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				if result.WorkflowRunID != tt.wantWorkflowID {
					t.Errorf("expected workflow run ID %d, got %d", tt.wantWorkflowID, result.WorkflowRunID)
				}
			}
		})
	}
}

func TestWorkflowRunInfoFromObj(t *testing.T) {
	run := &go_github.WorkflowRun{
		ID:              go_github.Ptr(int64(12345)),
		Name:            go_github.Ptr("Release"),
		HTMLURL:         go_github.Ptr("https://github.com/gravitational/example-repo/actions/runs/12345"),
		Actor:           &go_github.User{Login: go_github.Ptr("release-bot[bot]")},
		TriggeringActor: &go_github.User{Login: go_github.Ptr("some-human")},
		Repository: &go_github.Repository{
			Name:  go_github.Ptr("example-repo"),
			Owner: &go_github.User{Login: go_github.Ptr("gravitational")},
		},
		Status: go_github.Ptr("waiting"),
	}

	got := workflowRunInfoFromObj(run)

	want := WorkflowRunInfo{
		WorkflowID:      12345,
		Name:            "Release",
		HTMLURL:         "https://github.com/gravitational/example-repo/actions/runs/12345",
		Requester:       "release-bot[bot]",
		TriggeringActor: "some-human",
		Organization:    "gravitational",
		Repository:      "example-repo",
		Status:          CheckStatus("waiting"),
	}
	if got != want {
		t.Errorf("workflowRunInfoFromObj() = %+v, want %+v", got, want)
	}
}
