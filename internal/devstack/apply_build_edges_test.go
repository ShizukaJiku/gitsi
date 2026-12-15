package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestBuildComposeOwnedImageSuccessAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fail    bool
		wantErr string
	}{
		{name: "success"},
		{name: "compose failure", fail: true, wantErr: "compose build: compose rejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			e := Engine{Env: "local", Source: t.TempDir(), Manifest: Manifest{
				Project: "fixture", Compose: map[string]Group{"api": {Files: []string{"compose.yml"}}},
				Environments: map[string]Environment{"local": {}}, Components: map[string]Component{
					"api": {Service: "api-service", Group: "api"},
				}}, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if slices.Contains(args, "build") {
					calls++
					if !slices.Contains(args, "api-service") {
						t.Fatalf("compose build args = %v", args)
					}
					if tc.fail {
						return nil, errors.New("compose rejected")
					}
				}
				return nil, nil
			}}
			p := Plan{Components: []Planned{{Name: "api", Action: "build image and start"}}}
			err := e.build(t.Context(), p, &State{})
			if calls != 1 {
				t.Fatalf("Compose build calls = %d", calls)
			}
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("build error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestBuildSkipsHeldAndAlreadyBuiltImages(t *testing.T) {
	for _, tc := range []struct{ name string }{{"held"}, {"unchanged image"}} {
		t.Run(tc.name, func(t *testing.T) {
			source := t.TempDir()
			build := &Build{Command: []string{"make-image"}}
			inspectCalls, buildCalls := 0, 0
			e := Engine{Source: source, Work: filepath.Join(source, "work"), Manifest: Manifest{Components: map[string]Component{
				"api": {Image: "api:local", Build: build},
			}}, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if slices.Contains(args, "inspect") {
					inspectCalls++
					return []byte("sha256:existing\n"), nil
				}
				if slices.Contains(args, "make-image") {
					buildCalls++
				}
				return nil, nil
			}}
			if err := os.MkdirAll(e.Work, 0o700); err != nil {
				t.Fatal(err)
			}
			p := Plan{Components: []Planned{{Name: "api", Action: "build image and start"}}}
			state := State{Builds: map[string]string{}}
			if tc.name == "held" {
				p.Services = map[string]ServiceVersion{"api": {Hold: true}}
			} else {
				input, err := hashInputs(e.Source, build.projectInputs())
				if err != nil {
					t.Fatal(err)
				}
				key := fingerprint(map[string]string{"recipe": shortHash(build), "image": "api:local", "revision": "", "branch": "", "inputs": input})
				state.Builds["api"] = key + ":sha256:existing"
			}
			if err := e.build(t.Context(), p, &state); err != nil {
				t.Fatal(err)
			}
			if buildCalls != 0 {
				t.Fatalf("build command ran %d times", buildCalls)
			}
			wantInspects := 0
			if tc.name == "unchanged image" {
				wantInspects = 1
			}
			if inspectCalls != wantInspects {
				t.Fatalf("image inspection calls = %d, want %d", inspectCalls, wantInspects)
			}
		})
	}
}

func TestBuildRejectsMissingInputsAndMissingImageOutput(t *testing.T) {
	t.Run("missing input", func(t *testing.T) {
		source := t.TempDir()
		e := Engine{Source: source, Work: filepath.Join(source, "work"), Manifest: Manifest{Components: map[string]Component{
			"api": {Image: "api:local", Build: &Build{Inputs: []string{"absent.txt"}, Command: []string{"make-image"}}},
		}}, Run: func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			t.Fatal("missing input should fail before running commands")
			return nil, nil
		}}
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		err := e.build(t.Context(), Plan{Components: []Planned{{Name: "api", Action: "build image and start"}}}, &State{})
		if err == nil || !strings.Contains(err.Error(), "absent.txt") {
			t.Fatalf("missing input error = %v", err)
		}
	})

	t.Run("image was not produced", func(t *testing.T) {
		source := t.TempDir()
		e := Engine{Source: source, Work: filepath.Join(source, "work"), Manifest: Manifest{Components: map[string]Component{
			"api": {Image: "api:local", Build: &Build{Command: []string{"make-image"}}},
		}}, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if slices.Contains(args, "inspect") {
				return nil, errors.New("image not found")
			}
			return nil, nil
		}}
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		err := e.build(t.Context(), Plan{Components: []Planned{{Name: "api", Action: "build image and start"}}}, &State{})
		if err == nil || !strings.Contains(err.Error(), "build did not produce api:local") {
			t.Fatalf("missing image error = %v", err)
		}
	})
}

func TestPreflightCompletesWhenDockerAndSelectionAreReady(t *testing.T) {
	var calls [][]string
	e := Engine{Env: "local", Source: t.TempDir(), Manifest: Manifest{
		Project: "fixture", Environments: map[string]Environment{"local": {}},
		Compose:    map[string]Group{"default": {Files: []string{"compose.yml"}}},
		Components: map[string]Component{"api": {Service: "api", Group: "default"}},
	}, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		calls = append(calls, slices.Clone(args))
		if slices.Contains(args, "config") {
			return []byte(`{"services":{"api":{}}}`), nil
		}
		return []byte("ready"), nil
	}}
	if err := e.preflight(t.Context(), Plan{Components: []Planned{{Name: "api", Compose: "default"}}}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || !slices.Contains(calls[0], "version") || !slices.Contains(calls[1], "compose") || !slices.Contains(calls[2], "config") {
		t.Fatalf("preflight Docker checks = %v", calls)
	}
}

func TestValidateToolsReportsMavenThatIsPresentButCannotRun(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	jdk := filepath.Join(root, "jdk")
	if err := os.MkdirAll(filepath.Join(jdk, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	javac := "javac"
	maven := "mvn"
	if runtime.GOOS == "windows" {
		javac += ".exe"
		maven += ".exe"
	}
	if err := os.WriteFile(filepath.Join(jdk, "bin", javac), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	mavenMode := os.FileMode(0o600)
	if runtime.GOOS != "windows" {
		mavenMode = 0o700
	}
	if err := os.WriteFile(filepath.Join(bin, maven), nil, mavenMode); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("PATHEXT", ".EXE;.CMD;.BAT")
	e := Engine{Private: map[string]string{"JDK_17": jdk}, Manifest: Manifest{
		Components: map[string]Component{
			"api": {Build: &Build{Tools: []string{"mvn"}, Maven: &MavenImage{Java: "17"}}},
		},
	}, Run: func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, errors.New("maven runtime failed")
	}}
	err := e.validateTools(t.Context(), Plan{Components: []Planned{{Name: "api", Compose: "api"}}})
	if err == nil || !strings.Contains(err.Error(), "mvn does not run in this session") || !strings.Contains(err.Error(), "maven runtime failed") {
		t.Fatalf("validateTools error = %v", err)
	}
}
