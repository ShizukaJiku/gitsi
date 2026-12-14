package devstack

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestStateStagePersistsComponentFailure(t *testing.T) {
	e := fixture(t)
	want := errors.New("service did not start")
	var reported []string
	e.Stage = func(stage string) func(*error) {
		reported = append(reported, stage)
		return func(*error) {}
	}
	s := State{}
	err := e.stateStage(&s, "services", func() error { return componentFailure("api", want) })
	if !errors.Is(err, want) {
		t.Fatalf("stateStage error = %v, want wrapped component error", err)
	}
	if s.Stage != "services" || s.Component != "api" || s.Failure == "" {
		t.Fatalf("failed stage state = %+v", s)
	}
	loaded, err := e.Status()
	if err != nil || loaded.Stage != s.Stage || loaded.Component != s.Component || loaded.Failure != s.Failure {
		t.Fatalf("persisted failure = %+v, %v", loaded, err)
	}
	if len(reported) != 1 || reported[0] != "services" {
		t.Fatalf("stage callback = %v", reported)
	}
}

func TestRunStepUsesSuccessfulCheckAndFallsBackAfterFailedCheck(t *testing.T) {
	t.Run("successful check skips command", func(t *testing.T) {
		e := fixture(t)
		var calls [][]string
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			calls = append(calls, append([]string(nil), args...))
			return nil, nil
		}
		if err := e.runStep(t.Context(), Step{Check: []string{"check"}, Command: []string{"install"}}); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || strings.Join(calls[0], " ") != "check" {
			t.Fatalf("commands = %v, want only check", calls)
		}
	})

	t.Run("failed check runs command", func(t *testing.T) {
		e := fixture(t)
		checkErr := errors.New("not installed")
		commandErr := errors.New("install failed")
		var calls [][]string
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			calls = append(calls, append([]string(nil), args...))
			if args[0] == "check" {
				return nil, checkErr
			}
			return nil, commandErr
		}
		err := e.runStep(t.Context(), Step{Check: []string{"check"}, Command: []string{"install"}})
		if !errors.Is(err, commandErr) {
			t.Fatalf("runStep error = %v, want command error", err)
		}
		if len(calls) != 2 || calls[0][0] != "check" || calls[1][0] != "install" {
			t.Fatalf("commands = %v, want check then install", calls)
		}
	})
}

func TestRunStepEnsuresDeclaredNetworkWithoutRunningCommand(t *testing.T) {
	e := fixture(t)
	var calls [][]string
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if strings.Contains(strings.Join(args, " "), " inspect ") {
			return nil, errors.New("network does not exist")
		}
		return nil, nil
	}
	step := Step{
		Network: &DockerNetwork{Name: "app-bridge", Subnet: "10.24.0.0/16", IPRange: "10.24.8.0/21"},
		Command: []string{"must-not-run"},
	}
	if err := e.runStep(t.Context(), step); err != nil {
		t.Fatalf("runStep network: %v", err)
	}
	if len(calls) != 2 || !strings.Contains(strings.Join(calls[1], " "), "network create") || calls[1][len(calls[1])-1] != "app-bridge" {
		t.Fatalf("runner calls = %v, want network inspect then create", calls)
	}
}
