package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

// The project's gateway only knows that the edge is not there; the edge's own side knows why.
func TestNotConnectedSaysWhy(t *testing.T) {
	for status, want := range map[string]string{
		`{"connected":true,"connection_status":"ready"}`:                                "another gateway of the hub",
		`{"connected":false,"connection_status":"the hub does not trust edge ds-0011"}`: "project's gateway: the hub does not trust edge ds-0011",
		`{"connected":false}`: "(ds-0011) has not connected",
		"":                    "(ds-0011) has not connected",
	} {
		err := notConnected(t.Context(), func(context.Context, gateway.Command) (json.RawMessage, error) {
			if status == "" {
				return nil, errors.New("not running")
			}
			return json.RawMessage(status), nil
		}, "ds-0011")
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", status, err, want)
		}
	}
}

// The query the deadline cuts must not hide the reason the ones before it gave.
func TestWaitGatewayKeepsTheReasonWhenTheDeadlineCutsAQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	queries := 0
	err := waitGateway(ctx, nil, func(ctx context.Context) error {
		if queries++; queries == 1 {
			return errors.New("the reason")
		}
		cancel()
		return ctx.Err()
	})
	if err == nil || err.Error() != "the reason" {
		t.Fatal(err)
	}
}
