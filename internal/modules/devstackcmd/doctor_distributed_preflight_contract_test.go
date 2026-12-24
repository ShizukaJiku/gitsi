package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestEdgeFindingsTurnsHubDoctorFailureIntoWarning(t *testing.T) {
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.doctor": func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
			return nil, errors.New("hub temporarily unavailable")
		},
	}}
	env, _, _ := edgeEnv(hub)
	findings := edgeFindings(t.Context(), env, &devstack.Engine{Env: "dev"}, devstack.Plan{}, request{Project: "shop"}, "registered-revision", "", true)
	if len(findings) != 1 || findings[0].Side != "hub" || findings[0].Level != "warning" ||
		!strings.Contains(findings[0].Message, "hub temporarily unavailable") {
		t.Fatalf("findings after hub failure = %+v", findings)
	}
	if len(hub.calls) != 1 || hub.calls[0] != "devstack.doctor" {
		t.Fatalf("doctor request calls = %v", hub.calls)
	}
}

func TestSendBundleRejectsMissingSourceBeforeContactingHub(t *testing.T) {
	hub := &hubFake{}
	env, _, _ := edgeEnv(hub)
	_, err := sendBundle(t.Context(), env, filepath.Join(t.TempDir(), "missing-manifest"), devstack.Manifest{Project: "shop"}, false)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bundle from a missing source = %v", err)
	}
	if len(hub.calls) != 0 {
		t.Fatalf("hub contacted despite local bundle failure: %v", hub.calls)
	}
}
