package devstackcmd

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

// proxyURL is the only form the hub accepts: it ends up in build tool settings.
var proxyURL = regexp.MustCompile(`^http://gitsi:[A-Z2-7]+@127\.0\.0\.1:[0-9]{1,5}$`)

// buildProxy offers the edge's build destinations to the hub for one up. Without any, it returns an empty URL.
func buildProxy(ctx context.Context, env *module.Env) (string, func(), error) {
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
	url, stop, err := gateway.OfferBuildHosts(ctx, conn.RW, func() { conn.Close() }, opts.Directory, hosts, allowed)
	if err != nil {
		return "", none, err
	}
	_ = policy.Audit(env.Config.Policy, "devstack.proxy", fmt.Sprintf("%d build destinations offered", len(hosts)))
	if !env.Quiet {
		fmt.Fprintf(env.Stderr, "Builds on the hub reach %d destinations through this machine while up runs.\n", len(hosts))
	}
	return url, stop, nil
}
