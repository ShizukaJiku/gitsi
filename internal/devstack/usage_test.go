package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
)

func TestMeasureUsageCountsOnlyTheStacksContainers(t *testing.T) {
	e := fixture(t)
	p := Plan{Components: []Planned{{Name: "api", Kind: "service", Compose: "sample/api"}, {Name: "db", Kind: "infra", Compose: "sample/db"},
		{Name: "gone", Kind: "service", Compose: "sample/worker"}, {Name: "far", Kind: "remote"}}}
	project := e.composeProject("sample")
	var measured []string
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "ps"):
			return []byte("a1 " + project + "/api\na2 " + project + "/api\nd1 " + project + "/db\nw1 " + project + "/worker\nx1 other/api\n"), nil
		case slices.Contains(args, "stats"):
			measured = args[slices.Index(args, "{{json .}}")+1:]
			return []byte(`{"ID":"a1","MemUsage":"512MiB / 15GiB","CPUPerc":"1.50%"}
{"ID":"a2","MemUsage":"0.5GiB / 15GiB","CPUPerc":"120.00%"}
{"ID":"d1","MemUsage":"100.5KiB / 15GiB","CPUPerc":"0.00%"}
{"ID":"w1","MemUsage":"-- / --","CPUPerc":"--"}
`), nil
		case slices.Contains(args, "info"):
			return []byte("16106127360\n"), nil
		}
		return nil, errors.New("unexpected")
	}
	u, err := e.MeasureUsage(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(measured, []string{"a1", "a2", "d1", "w1"}) {
		t.Errorf("measured %v", measured)
	}
	if u.Components["api"] != (Usage{1 << 30, 121.5}) || u.Components["db"] != (Usage{102912, 0}) || len(u.Components) != 2 || u.Containers != 3 || u.DockerTotal != 15<<30 {
		t.Errorf("%+v", u)
	}
	if total := u.Total(); total != (Usage{1<<30 + 102912, 121.5}) {
		t.Errorf("total %+v", total)
	}
}

func TestDockerBytesReadsWhatDockerWrites(t *testing.T) {
	for text, want := range map[string]int64{"0B": 0, "1.5KiB": 1536, " 2GiB ": 2 << 30, "3kB": 3000, "--": -1, "": -1, "xMiB": -1} {
		if got, ok := dockerBytes(text); ok != (want >= 0) || ok && got != want {
			t.Errorf("%q = %d %v, want %d", text, got, ok, want)
		}
	}
}
