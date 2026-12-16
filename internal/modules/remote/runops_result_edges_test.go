package remote

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestRunGetHubResultEdgeCases(t *testing.T) {
	ctx := context.Background()
	e, _ := env(t, &fakeEx{})
	hub := hubEnvFor(e)
	var target string
	cases := []struct {
		name    string
		list    func(context.Context, *module.Env) ([]Job, error)
		send    func(context.Context, string, string, string) (string, error)
		args    getArgs
		wantID  string
		wantErr string
		noPath  bool
	}{
		{
			name:   "missing path is a normal result",
			list:   listJobs,
			send:   func(context.Context, string, string, string) (string, error) { return "", os.ErrNotExist },
			args:   getArgs{Repo: "project", Path: "TestResults"},
			noPath: true,
		},
		{
			name:    "unparseable outbox response",
			list:    listJobs,
			send:    func(context.Context, string, string, string) (string, error) { return "unexpected response", nil },
			args:    getArgs{Repo: "project", Path: "TestResults"},
			wantErr: "could not leave it in the outbox",
		},
		{
			name: "valid response returns id even with send error",
			list: listJobs,
			send: func(_ context.Context, _ string, path, _ string) (string, error) {
				target = path
				return "id 0123456789abcdef", errors.New("send reported a warning")
			},
			args:   getArgs{Repo: "project", Path: "TestResults"},
			wantID: "0123456789abcdef",
		},
		{
			name: "job listing error propagates",
			list: func(context.Context, *module.Env) ([]Job, error) { return nil, errors.New("listing failed") },
			send: func(context.Context, string, string, string) (string, error) {
				t.Fatal("send after listing error")
				return "", nil
			},
			args:    getArgs{Job: "01234567", Path: "TestResults"},
			wantErr: "listing failed",
		},
		{
			name: "job without its own working folder",
			list: func(context.Context, *module.Env) ([]Job, error) { return []Job{{ID: "01234567"}}, nil },
			send: func(context.Context, string, string, string) (string, error) {
				t.Fatal("send for job without folder")
				return "", nil
			},
			args:    getArgs{Job: "01234567", Path: "TestResults"},
			wantErr: "without its own folder",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op := runOps(tc.list, tc.send)[1]
			raw, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			got, err := op.Run(ctx, hub, raw, nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			result := got.(leftItem)
			if result.ID != tc.wantID || result.NoPath != tc.noPath {
				t.Fatalf("result = %+v", result)
			}
		})
	}
	if !strings.HasSuffix(target, "/work/project/TestResults") {
		t.Fatalf("target = %q", target)
	}
}
