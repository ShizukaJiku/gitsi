package devstack

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestRetainDevelopmentOnCompatibleApply(t *testing.T) {
	item := Planned{Name: "api", Repo: "app", Kind: "service", Compose: "app/api", Image: "app:latest"}
	held := ServiceVersion{Hold: true, DebugPort: 5005, Commit: "held-commit"}
	applied := &Plan{
		Environment: "local",
		Components:  []Planned{item},
		Services:    map[string]ServiceVersion{"api": held},
	}
	for _, tc := range []struct {
		name, profile, image, debug string
		worktrees                   map[string]string
		wantHold, wantError         bool
	}{
		{name: "compatible", profile: "local", image: item.Image, debug: "jvm", wantHold: true},
		{name: "new environment", profile: "dev", image: item.Image, debug: "jvm"},
		{name: "explicit worktree", profile: "local", image: item.Image, debug: "jvm", worktrees: map[string]string{"app": "replacement"}},
		{name: "changed image", profile: "local", image: "app:new", debug: "jvm", wantError: true},
		{name: "removed debugging", profile: "local", image: item.Image, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Engine{Manifest: Manifest{Components: map[string]Component{"api": {Debug: tc.debug}}}, Worktrees: tc.worktrees}
			current := item
			current.Image = tc.image
			next := &Plan{Environment: tc.profile, Components: []Planned{current}}
			err := e.retainDevelopment(next, applied, e)
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "run devstack follow") {
					t.Fatalf("expected the held service to block apply, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			version, exists := next.Services[item.Name]
			if exists != tc.wantHold || tc.wantHold && (version.Commit != held.Commit || !version.Hold || version.DebugPort != held.DebugPort) {
				t.Fatalf("held service = %+v, exists = %v", version, exists)
			}
		})
	}
}

func TestValidateHeldImagesRequiresTheRecordedImage(t *testing.T) {
	item := Planned{Name: "api", Compose: "app/api", Image: "app:latest"}
	p := Plan{Components: []Planned{item, {Name: "ordinary"}}, Services: map[string]ServiceVersion{"api": {Hold: true}}}
	for _, tc := range []struct {
		name, recorded, inspected string
		runErr                    error
		wantSuccess               bool
	}{
		{name: "same image", recorded: "sha256:old", inspected: "sha256:old\n", wantSuccess: true},
		{name: "missing recorded image", inspected: "sha256:old"},
		{name: "different image", recorded: "sha256:old", inspected: "sha256:new"},
		{name: "daemon unavailable", recorded: "sha256:old", runErr: errors.New("Docker unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			e := Engine{Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				calls++
				if args[len(args)-1] != item.Image {
					t.Fatalf("inspected the wrong service: %v", args)
				}
				return []byte(tc.inspected), tc.runErr
			}}
			change := &transition{Images: map[string]runningImage{e.identity(item): {ID: tc.recorded}}}
			err := e.validateHeldImages(t.Context(), p, change)
			if tc.wantSuccess && err != nil || !tc.wantSuccess && (err == nil || !strings.Contains(err.Error(), "held container image changed or is missing")) {
				t.Fatalf("validation returned %v", err)
			}
			if calls != 1 {
				t.Fatalf("inspect calls = %d", calls)
			}
		})
	}
}
