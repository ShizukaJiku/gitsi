package services

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

var portCases = map[int]bool{-1: false, 0: false, 1: true, 65535: true, 65536: false}

func TestAddHubPortBounds(t *testing.T) {
	for port, ok := range portCases {
		if port == 0 {
			continue // 0 means the preset
		}
		_, err := Add(config.Default(), "web", port, 8080)
		if refused := err != nil && strings.Contains(err.Error(), "invalid hub port"); refused == ok {
			t.Errorf("port %d: %v", port, err)
		}
	}
}

func TestDockerPortBounds(t *testing.T) {
	for port, ok := range portCases {
		if got := parseDockerPorts(fmt.Sprintf("web|0.0.0.0:%d->80/tcp\n", port)); (len(got) == 1) != ok {
			t.Errorf("docker line with port %d: %+v", port, got)
		}
		e, _ := env(t, &dockerTr{raw: fmt.Sprintf(`{"v":1,"ok":true,"result":[{"name":"web","remote_port":%d}]}`, port)})
		e.Config.Policy.AllowServices = true
		got, err := dockerServices(context.Background(), e)
		if err != nil || (len(got) == 1) != ok {
			t.Errorf("hub answer with port %d: %+v %v", port, got, err)
		}
	}
}
