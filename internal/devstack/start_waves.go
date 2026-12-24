package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/par"
)

type startGroup struct {
	compose   string
	effective string
	items     []Planned
}

type composeContainer struct {
	Service string `json:"Service"`
	State   string `json:"State"`
	Health  string `json:"Health"`
}

// startWaves waits once for each group of services whose dependencies are already ready.
func (e Engine) startWaves(ctx context.Context, items []Planned, ready map[string]bool, s *State, preserve bool, effectiveFor func(Planned) string) error {
	remaining := slices.Clone(items)
	limit := e.Manifest.Parallel
	for len(remaining) > 0 {
		var wave, waiting []Planned
		var singles []*startGroup
		for _, item := range remaining {
			needs := item.Requires
			if limit > 0 { // services do not wait for each other, only for what they declare they cannot start without
				needs = slices.DeleteFunc(slices.Clone(e.Manifest.Components[item.Name].StartsAfter),
					func(name string) bool { return !slices.Contains(item.Requires, name) }) // left out by stop -force
			}
			if slices.ContainsFunc(needs, func(name string) bool { return !ready[name] }) {
				continue
			}
			behind := e.behind(needs)
			if slices.ContainsFunc(remaining, func(other Planned) bool { return other.Name != item.Name && slices.Contains(behind, other.Name) }) {
				waiting = append(waiting, item)
				continue
			}
			wave = append(wave, item)
		}
		if len(wave) == 0 {
			wave = waiting // they need each other through a virtual component: nothing to wait for
		}
		if len(wave) == 0 {
			return fmt.Errorf("cannot start services because their dependencies are not ready")
		}
		groups := map[string]*startGroup{}
		for _, item := range wave {
			component := e.Manifest.Components[item.Name]
			effective := effectiveFor(item)
			key := component.Group + "\x00" + effective
			group := groups[key]
			if group == nil {
				group = &startGroup{compose: component.Group, effective: effective}
				groups[key] = group
			}
			group.items = append(group.items, item)
		}
		for _, key := range sortedKeys(groups) {
			group := groups[key]
			if preserve {
				count := len(group.items)
				group.items = e.onlyUnhealthy(ctx, group)
				if len(group.items) == 0 {
					e.report(fmt.Sprintf("Skipped %d already healthy services", count))
					continue
				}
			}
			if limit > 0 {
				for _, item := range group.items {
					singles = append(singles, &startGroup{compose: group.compose, effective: group.effective, items: []Planned{item}})
				}
			}
			for _, item := range group.items {
				if s.change != nil {
					if err := e.touch(s, item); err != nil {
						return err
					}
				}
			}
			if limit == 0 {
				if err := e.upGroup(ctx, group, s, preserve); err != nil {
					return err
				}
			}
		}
		if len(singles) > 0 {
			if err := e.upParallel(ctx, limit, singles, s, preserve); err != nil {
				return err
			}
		}
		for _, item := range wave {
			ready[item.Name] = true
		}
		remaining = slices.DeleteFunc(remaining, func(item Planned) bool {
			return ready[item.Name]
		})
	}
	return nil
}

// behind are the components that answer for the virtual ones in needs, which have no container to wait for.
func (e Engine) behind(needs []string) (found []string) {
	seen := map[string]bool{}
	for queue := slices.Clone(needs); len(queue) > 0; queue = queue[1:] {
		c := e.Manifest.Components[queue[0]]
		if seen[queue[0]] || c.Kind != "virtual" {
			continue
		}
		seen[queue[0]] = true
		found = append(append(found, c.ServedBy), c.Requires...)
		queue = append(append(queue, c.ServedBy), c.Requires...)
	}
	return found
}

// upGroup starts the services of one Compose project with a single up and waits for them to be healthy.
func (e Engine) upGroup(ctx context.Context, group *startGroup, s *State, preserve bool) error {
	services := make([]string, 0, len(group.items))
	for _, item := range group.items {
		services = append(services, e.Manifest.Components[item.Name].Service)
	}
	if !preserve {
		if err := e.recreate(ctx, group, s.retry); err != nil {
			return err
		}
	}
	label := strings.Join(services, ", ")
	args := []string{"up", "-d", "--no-deps", "--no-build", "--wait", "--wait-timeout", "600"}
	if preserve {
		args = append(args, "--no-recreate")
	}
	args = append(args, services...)
	e.report(fmt.Sprintf("Starting %d services and checking health: %s", len(services), label))
	begin := time.Now()
	startCtx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	watched := e.watchServices(startCtx, group, begin)
	_, err := e.composeIn(startCtx, Component{Group: group.compose}, group.effective, args...)
	watched(err == nil)
	cancel()
	e.report(fmt.Sprintf("Started %d services in %s", len(services), time.Since(begin).Round(time.Millisecond)))
	if err != nil {
		compose := func(args ...string) ([]byte, error) {
			return e.composeIn(ctx, Component{Group: group.compose}, group.effective, args...)
		}
		failure := fmt.Errorf("services %s failed to start or become healthy: %w", label, err)
		for _, item := range group.items {
			service := e.Manifest.Components[item.Name].Service
			if len(group.items) == 1 || failedContainer(err.Error(), service) {
				return componentFailure(item.Name, fmt.Errorf("service failed to start or become healthy: %w%s", err, e.serviceLogs(compose, item.Name, service)))
			}
		}
		// the failed container can be a dependency outside this wave: blame it, not whoever was waiting for it
		if found := unhealthyContainer.FindStringSubmatch(err.Error()); found != nil {
			for name, item := range e.Manifest.Components {
				if item.Group == group.compose && item.Service != "" && failedContainer(err.Error(), item.Service) {
					return fmt.Errorf("%w\n--- %s ---%s", failure, found[1], e.serviceLogs(compose, name, item.Service))
				}
			}
		}
		return failure
	}
	for _, item := range group.items {
		if err := e.checkDebugPort(ctx, item, s, group.effective); err != nil {
			return err
		}
	}
	return nil
}

// upParallel starts each service on its own, at most limit at a time. Without KeepOnFailure the first failure stops the rest,
// which the rollback would undo anyway; with it the others go on, and every failure is reported.
func (e Engine) upParallel(ctx context.Context, limit int, singles []*startGroup, s *State, preserve bool) error {
	e.report(fmt.Sprintf("Starting %d services, %d at a time", len(singles), limit))
	live := newLiveSet(len(singles), "ready")
	e.serializeProgress(func(message string) bool { // each service's own start lines would overwrite the shared count on the row
		return strings.HasPrefix(message, "Starting ") || strings.HasPrefix(message, "Started ")
	})
	defer live.watch(e.report)()
	var mu sync.Mutex
	var failures []error
	err := par.Each(ctx, limit, len(singles), func(ctx context.Context, i int) error {
		name := singles[i].items[0].Name
		e.report(live.start(name))
		err := e.upGroup(ctx, singles[i], s, preserve)
		e.report(live.finish(name))
		if err != nil && e.KeepOnFailure {
			mu.Lock()
			defer mu.Unlock()
			failures = append(failures, err)
			return nil
		}
		return err
	})
	return errors.Join(append(failures, err)...)
}

// recreate creates again the unhealthy containers of the group, which Compose leaves as they are when nothing changed; with all,
// also those that are not ready: this up continues one that failed.
func (e Engine) recreate(ctx context.Context, group *startGroup, all bool) error {
	args := []string{"up", "-d", "--no-deps", "--no-build", "--force-recreate"}
	failed := e.unhealthy(ctx, group)
	if all {
		failed = e.onlyUnhealthy(ctx, group)
	}
	if len(failed) == 0 {
		return nil
	}
	for _, item := range failed {
		args = append(args, e.Manifest.Components[item.Name].Service)
	}
	_, err := e.composeIn(ctx, Component{Group: group.compose}, group.effective, args...)
	return err
}

// unhealthyContainer is how Compose names the container that made a wait fail; its "Waiting" lines name every other one.
var unhealthyContainer = regexp.MustCompile(`container (\S+) (?:is unhealthy|exited)`)

func failedContainer(output, service string) bool {
	name := regexp.MustCompile(`[-_]` + regexp.QuoteMeta(service) + `[-_]\d+$`)
	for _, found := range unhealthyContainer.FindAllStringSubmatch(output, -1) {
		if name.MatchString(found[1]) {
			return true
		}
	}
	return false
}

// pollEvery is how often the services being waited for are looked at, for their rows.
var pollEvery = 2 * time.Second

// watchServices reports a row per service of the group as it becomes ready, while Compose waits for all of them, and what is
// still pending. The returned function ends the watch; after a successful wait it reports the rows not seen yet.
func (e Engine) watchServices(ctx context.Context, group *startGroup, begin time.Time) func(succeeded bool) {
	if e.Progress == nil {
		return func(bool) {}
	}
	pending := map[string]bool{}
	for _, item := range group.items {
		pending[e.Manifest.Components[item.Name].Service] = true
	}
	ready := func(service string) {
		delete(pending, service)
		e.report(fmt.Sprintf("Service %-28s ready %4.0f s", service, time.Since(begin).Seconds()))
	}
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(pollEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			states, err := e.serviceStates(ctx, group)
			if err != nil {
				continue
			}
			for _, service := range sortedKeys(pending) {
				if states[service] {
					ready(service)
				}
			}
			if len(pending) > 0 && len(group.items) > 1 {
				e.report(fmt.Sprintf("Waiting for %d of %d: %s", len(pending), len(group.items), strings.Join(sortedKeys(pending), ", ")))
			}
		}
	}()
	return func(succeeded bool) {
		stop()
		<-done
		if succeeded {
			for _, service := range sortedKeys(pending) {
				ready(service)
			}
		}
	}
}

// groupContainers are the containers of those services of the group, as Compose lists them.
func (e Engine) groupContainers(ctx context.Context, group *startGroup, services []string) (found []composeContainer, err error) {
	args := append([]string{"ps", "--all", "--format", "json"}, services...)
	out, err := e.composeIn(ctx, Component{Group: group.compose}, group.effective, args...)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var container composeContainer
		if err := decoder.Decode(&container); err != nil {
			return found, nil
		}
		found = append(found, container)
	}
}

// serviceStates says, per service of the group that has a container, whether all of them run and are healthy.
func (e Engine) serviceStates(ctx context.Context, group *startGroup) (map[string]bool, error) {
	services := make([]string, 0, len(group.items))
	wanted := map[string]bool{}
	for _, item := range group.items {
		service := e.Manifest.Components[item.Name].Service
		services = append(services, service)
		wanted[service] = true
	}
	containers, err := e.groupContainers(ctx, group, services)
	if err != nil {
		return nil, err
	}
	healthy := map[string]bool{}
	for _, container := range containers {
		if wanted[container.Service] {
			up := container.State == "running" && (container.Health == "" || container.Health == "healthy")
			if previous, seen := healthy[container.Service]; seen {
				up = up && previous
			}
			healthy[container.Service] = up
		}
	}
	return healthy, nil
}

// onlyUnhealthy avoids another Compose up/wait for services that are already running and healthy on an unchanged resume.
// If Compose cannot report status, it returns the full group so the normal up path remains authoritative.
func (e Engine) onlyUnhealthy(ctx context.Context, group *startGroup) []Planned {
	healthy, err := e.serviceStates(ctx, group)
	if err != nil {
		return group.items
	}
	remaining := make([]Planned, 0, len(group.items))
	for _, item := range group.items {
		if !healthy[e.Manifest.Components[item.Name].Service] {
			remaining = append(remaining, item)
		}
	}
	return remaining
}

// unhealthy are the services of the group whose container says so: not one that is still starting, nor one without a container.
func (e Engine) unhealthy(ctx context.Context, group *startGroup) []Planned {
	var services []string
	for _, item := range group.items {
		services = append(services, e.Manifest.Components[item.Name].Service)
	}
	containers, err := e.groupContainers(ctx, group, services)
	if err != nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(group.items), func(item Planned) bool {
		return !slices.ContainsFunc(containers, func(c composeContainer) bool {
			return c.Service == e.Manifest.Components[item.Name].Service && c.Health == "unhealthy"
		})
	})
}

func (e Engine) checkDebugPort(ctx context.Context, item Planned, s *State, effective string) error {
	if item.Kind == "job" || item.Compose == "" || s.Pending == nil {
		return nil
	}
	port := s.Pending.Services[item.Name].DebugPort
	if port == 0 {
		return nil
	}
	c := e.Manifest.Components[item.Name]
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	// Ask Compose for this service's own mapping: the address is announced only if its container publishes it.
	out, err := e.composeIn(ctx, c, effective, "port", c.Service, strconv.Itoa(jdwpPort))
	if published := strings.Fields(string(out)); err != nil || !slices.Contains(published, address) {
		seen := "nothing"
		if len(published) > 0 {
			seen = fmt.Sprintf("%q", strings.Join(published, " "))
		}
		return componentFailure(item.Name, fmt.Errorf("the JVM debugger was not announced on %s: Compose service %s publishes its port %d on %s; check that service's ports in its Compose files",
			address, c.Service, jdwpPort, seen))
	}
	return nil
}
