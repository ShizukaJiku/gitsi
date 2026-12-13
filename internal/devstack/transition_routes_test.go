package devstack

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCaptureRoutesSnapshotsExistingAndMissingFilesOnlyOnce(t *testing.T) {
	e := Engine{Work: t.TempDir()}
	if err := os.MkdirAll(filepath.Dir(e.routesFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.routesFile(), []byte("route: original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := State{change: &transition{}}
	if err := e.captureRoutes(&s); err != nil {
		t.Fatal(err)
	}
	if !s.change.RoutesCaptured || string(s.change.Routes) != "route: original\n" || s.change.RouteMarker != nil {
		t.Fatalf("captured routes = %+v", s.change)
	}
	if err := os.WriteFile(e.routesFile(), []byte("route: updated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.captureRoutes(&s); err != nil || string(s.change.Routes) != "route: original\n" {
		t.Fatalf("second capture changed the snapshot: %+v, %v", s.change, err)
	}
	missing := Engine{Work: t.TempDir()}
	state := State{change: &transition{}}
	if err := missing.captureRoutes(&state); err != nil || !state.change.RoutesCaptured || state.change.Routes != nil || state.change.RouteMarker != nil {
		t.Fatalf("missing route files capture = %+v, %v", state.change, err)
	}
}

func TestCaptureRoutesReturnsReadFailuresWithoutMarkingCaptured(t *testing.T) {
	e := Engine{Work: t.TempDir()}
	if err := os.MkdirAll(filepath.Dir(e.routesFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.routesFile(), 0o700); err != nil {
		t.Fatal(err)
	}
	s := State{change: &transition{}}
	if err := e.captureRoutes(&s); err == nil || s.change.RoutesCaptured {
		t.Fatalf("route read failure = %v, captured=%v", err, s.change.RoutesCaptured)
	}
	if err := os.Remove(e.routesFile()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.routesMarker(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := e.captureRoutes(&s); err == nil || s.change.RoutesCaptured {
		t.Fatalf("marker read failure = %v, captured=%v", err, s.change.RoutesCaptured)
	}
}
