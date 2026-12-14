package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
)

func TestRestoreServiceRetagsMutableImagesWhenNeeded(t *testing.T) {
	tagFailure := errors.New("cannot restore image tag")
	composeFailure := errors.New("compose unavailable")
	for _, tc := range []struct {
		name                 string
		image                runningImage
		inspect              string
		tagErr, composeErr   error
		wantInspect, wantTag bool
		wantErr              error
	}{
		{name: "no prior image"},
		{name: "immutable image", image: runningImage{Reference: "sha256:abc", ID: "sha256:abc"}},
		{name: "mutable image still present", image: runningImage{Reference: "fixture/api:latest", ID: "sha256:old"}, inspect: "sha256:old", wantInspect: true},
		{name: "mutable image needs retag", image: runningImage{Reference: "fixture/api:latest", ID: "sha256:old"}, inspect: "sha256:new", wantInspect: true, wantTag: true},
		{name: "retag failed", image: runningImage{Reference: "fixture/api:latest", ID: "sha256:old"}, inspect: "sha256:new", tagErr: tagFailure, wantInspect: true, wantTag: true, wantErr: tagFailure},
		{name: "compose failed", composeErr: composeFailure, wantErr: composeFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fixture(t)
			var inspect, tag, compose bool
			e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				switch {
				case slices.Contains(args, "inspect"):
					inspect = true
					return []byte(tc.inspect), nil
				case slices.Contains(args, "tag"):
					tag = true
					return nil, tc.tagErr
				default:
					compose = true
					return nil, tc.composeErr
				}
			}
			err := e.restoreService(t.Context(), Planned{Name: "api"}, "effective-old", tc.image)
			wantCompose := tc.wantErr != tagFailure
			if !errors.Is(err, tc.wantErr) || inspect != tc.wantInspect || tag != tc.wantTag || compose != wantCompose {
				t.Fatalf("restoreService error=%v inspect=%v tag=%v compose=%v", err, inspect, tag, compose)
			}
		})
	}
}
