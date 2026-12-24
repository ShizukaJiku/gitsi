package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Usage is what a component's containers use right now.
type Usage struct {
	Memory int64   `json:"memory"` // bytes
	CPU    float64 `json:"cpu"`    // percent of one processor, as docker stats gives it: over 100 with several
}

// StackUsage is what the applied selection uses of the Docker that runs it.
type StackUsage struct {
	Components  map[string]Usage `json:"components"`
	Containers  int              `json:"containers"`
	DockerTotal int64            `json:"docker_memory,omitempty"` // bytes Docker has for every container
}

// Total adds up every component.
func (u StackUsage) Total() (sum Usage) {
	for _, c := range u.Components {
		sum.Memory += c.Memory
		sum.CPU += c.CPU
	}
	return sum
}

// MeasureUsage asks Docker what the running containers of p use. It takes the couple of seconds docker stats samples for.
func (e Engine) MeasureUsage(ctx context.Context, p Plan) (*StackUsage, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	names := map[string]string{} // Compose identity -> component
	for _, item := range p.Components {
		if item.Compose != "" && item.Kind != "job" {
			names[e.identity(item)] = item.Name
		}
	}
	out, err := e.Run(ctx, e.Work, nil, nil, append(e.docker(), "ps", "--no-trunc", "--filter", "label=com.docker.compose.project",
		"--format", `{{.ID}} {{.Label "com.docker.compose.project"}}/{{.Label "com.docker.compose.service"}}`)...)
	if err != nil {
		return nil, errors.New("cannot list the running containers")
	}
	usage := &StackUsage{Components: map[string]Usage{}}
	owner := map[string]string{}
	args := append(e.docker(), "stats", "--no-stream", "--no-trunc", "--format", "{{json .}}")
	for line := range strings.Lines(string(out)) {
		id, identity, _ := strings.Cut(strings.TrimSpace(line), " ")
		if name := names[identity]; name != "" {
			owner[id] = name
			args = append(args, id)
		}
	}
	if len(owner) == 0 {
		return usage, nil
	}
	if out, err = e.Run(ctx, e.Work, nil, nil, args...); err != nil {
		return nil, errors.New("cannot measure the running containers")
	}
	for line := range strings.Lines(string(out)) {
		var row struct{ ID, MemUsage, CPUPerc string }
		if json.Unmarshal([]byte(line), &row) != nil || owner[row.ID] == "" {
			continue
		}
		used, _, _ := strings.Cut(row.MemUsage, "/")
		memory, ok := dockerBytes(used)
		cpu, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(row.CPUPerc), "%"), 64)
		if !ok || err != nil {
			continue // it stopped while it was measured: Docker writes "--"
		}
		c := usage.Components[owner[row.ID]]
		usage.Components[owner[row.ID]] = Usage{c.Memory + memory, c.CPU + cpu}
		usage.Containers++
	}
	if out, err := e.Run(ctx, e.Work, nil, nil, append(e.docker(), "info", "--format", "{{.MemTotal}}")...); err == nil {
		usage.DockerTotal, _ = strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	}
	return usage, nil
}

// dockerBytes reads a size as docker stats writes it ("12.3MiB").
func dockerBytes(text string) (int64, bool) {
	text = strings.TrimSpace(text)
	for _, unit := range []struct {
		name string
		size float64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"kB", 1e3}, {"MB", 1e6}, {"GB", 1e9}, {"B", 1}} {
		if number, ok := strings.CutSuffix(text, unit.name); ok {
			n, err := strconv.ParseFloat(number, 64)
			return int64(n * unit.size), err == nil && n >= 0
		}
	}
	return 0, false
}
