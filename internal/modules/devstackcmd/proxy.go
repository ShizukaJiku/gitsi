package devstackcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// proxyURL is the only form the hub accepts: it ends up in build tool settings.
var proxyURL = regexp.MustCompile(`^http://gitsi:[A-Z2-7]+@127\.0\.0\.1:[0-9]{1,5}$`)

func localEdge() string {
	edge, user := watch.LocalIdentity()
	return user + "@" + edge
}

// hubProxy is the proxy a hub-side build uses: the one of edge via, else the only one open, else none. It is validated like a
// proxy that comes in a request, because it ends up in build tool settings.
func hubProxy(via string) (string, error) {
	opts, err := gateway.LocalOptions()
	if err != nil {
		return "", err
	}
	url, err := gateway.ResolveProxy(opts.Directory, via)
	if err == nil && url != "" && !proxyURL.MatchString(url) {
		err = errors.New("the registered build proxy is malformed")
	}
	return url, err
}

// buildProxy offers the edge's build destinations to the hub for one up. When shared, the hub also lists it for other sessions
// (devstack proxy); an up's own proxy stays private to its builds. Without any, it returns an empty URL.
func buildProxy(ctx context.Context, env *module.Env, shared bool, closed func()) (string, func(), error) {
	none := func() {}
	opts, err := gateway.LocalOptions()
	if err != nil {
		return "", none, err
	}
	hosts, err := gateway.BuildHosts(opts.Directory)
	if err != nil {
		return "", none, fmt.Errorf("read the edge's gateway targets: %w", err)
	}
	if len(hosts) == 0 {
		return "", none, nil
	}
	if err := policy.Check(env.Config.Policy, policy.Gateway); err != nil {
		fmt.Fprintln(env.Stderr, "Build destinations are not offered to the hub:", err)
		return "", none, nil
	}
	conn, err := hubclient.Dial(ctx, env.Transport, gateway.ProxyCapability)
	if err != nil {
		return "", none, err
	}
	if !conn.Has(gateway.ProxyCapability) {
		conn.Close()
		return "", none, errors.New("the hub has no build proxy: publish the same gitsi on both machines")
	}
	allowed := func() bool {
		current, err := config.Load()
		return err == nil && current.Policy.AllowGateway
	}
	edge := ""
	if shared {
		edge = localEdge()
	}
	url, stop, err := gateway.OfferBuildHosts(ctx, conn.RW, func() {
		conn.Close()
		if closed != nil {
			closed()
		}
	}, opts.Directory, edge, hosts, allowed)
	if err != nil {
		return "", none, err
	}
	_ = policy.Audit(env.Config.Policy, "devstack.proxy", fmt.Sprintf("%d build destinations offered", len(hosts)))
	if !env.Quiet {
		fmt.Fprintf(env.Stderr, "Builds on the hub reach %d destinations through this machine while up runs.\n", len(hosts))
	}
	return url, stop, nil
}

// proxies lists the build proxies edges keep open on the hub.
// listBuildProxies isolates the live-loopback probe so command output can be tested without depending on the host firewall.
var listBuildProxies = gateway.ListProxies

func proxies(_ context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("devstack proxies", env.Stderr)
	if pos, err := module.ParseInterleaved(fs, args); err != nil || len(pos) != 0 {
		if err == nil {
			err = errors.New("usage: gitsi devstack proxies")
		}
		return err
	}
	opts, err := gateway.LocalOptions()
	if err != nil {
		return err
	}
	live, err := listBuildProxies(opts.Directory)
	if err != nil {
		return err
	}
	if env.JSON {
		for i := range live {
			live[i].URL = "" // the URL carries the proxy's password
		}
		return env.PrintJSON(live)
	}
	if len(live) == 0 {
		fmt.Fprintln(env.Stdout, "No edge keeps a build proxy open. On the VPN edge: gitsi devstack proxy")
	}
	for _, info := range live {
		fmt.Fprintf(env.Stdout, "%s  since %s  %d destinations\n", info.Edge, info.Since.Format("15:04:05"), len(info.Hosts))
	}
	return nil
}

// proxy keeps this edge's build proxy open for hub-side builds (devstack debug, follow) until Ctrl+C.
func proxy(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("devstack proxy", env.Stderr)
	if pos, err := module.ParseInterleaved(fs, args); err != nil || len(pos) != 0 {
		if err == nil {
			err = errors.New("usage: gitsi devstack proxy")
		}
		return err
	}
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt)
	defer cancel()
	opts, err := gateway.LocalOptions()
	if err != nil {
		return err
	}
	hosts, err := gateway.BuildHosts(opts.Directory)
	if err != nil {
		return fmt.Errorf("read the edge's gateway targets: %w", err)
	}
	if len(hosts) == 0 {
		return errors.New("this edge offers no build destinations: apply a gateway configuration with build targets first")
	}
	lost, stop, err := offerProxy(ctx, env)
	if err != nil {
		return err
	}
	defer func() { stop() }()
	fmt.Fprintf(env.Stdout, "Build proxy open as %s for %d destinations. Ctrl+C closes it.\n", localEdge(), len(hosts))
	for _, h := range hosts {
		fmt.Fprintln(env.Stdout, "  "+h)
	}
	updated := replaced(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-updated: // changing now would cut the builds in progress
			updated = nil
			fmt.Fprintln(env.Stderr, "gitsi was updated: the build proxy goes on with the previous version. To change it when no build runs, close it and open it again.")
			continue
		case <-lost:
		}
		stop()
		stop = func() {}
		fmt.Fprintln(env.Stderr, "The connection with the hub dropped; builds in progress lost it. Reconnecting...")
		for wait := proxyRetry; ; wait = min(2*wait, time.Minute) {
			if !transport.Sleep(ctx, wait) {
				return nil
			}
			if err := policy.Live(policy.Gateway); err != nil {
				return err // turned off meanwhile: that is why the session ended
			}
			again, end, err := offerProxy(ctx, env)
			if err == nil {
				lost, stop = again, end
				break
			}
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, errProxyOff) || fault.Permanent(err) {
				return err
			}
			fmt.Fprintln(env.Stderr, "Not yet:", err)
		}
		fmt.Fprintln(env.Stdout, "Build proxy open again.")
	}
}

// proxyRetry is the first wait before offering the proxy again; it doubles up to a minute. A variable for tests.
var proxyRetry = 5 * time.Second

var errProxyOff = errors.New("the build proxy was not opened: the gateway policy is off")

// offerProxy opens the shared build proxy; lost is closed when its session with the hub ends.
func offerProxy(ctx context.Context, env *module.Env) (lost <-chan struct{}, stop func(), err error) {
	ended := make(chan struct{})
	url, stop, err := buildProxy(ctx, env, true, sync.OnceFunc(func() { close(ended) }))
	if err == nil && url == "" {
		err = errProxyOff
	}
	return ended, stop, err
}
