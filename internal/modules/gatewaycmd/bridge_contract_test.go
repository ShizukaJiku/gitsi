package gatewaycmd

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func TestBridgeRequiresADedicatedGatewayChannel(t *testing.T) {
	b := &bridge{}
	if !b.Handles(proto.KindGateway) || !b.TakesOver(proto.KindGateway) || b.Handles(proto.KindHello) {
		t.Fatal("gateway bridge claimed the wrong protocol kinds")
	}
	if err := b.Handle(context.Background(), proto.Frame{}, io.Discard); err == nil || !strings.Contains(err.Error(), "dedicated channel") {
		t.Fatalf("generic gateway frame returned %v", err)
	}
}
