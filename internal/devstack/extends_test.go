package devstack

import (
	"slices"
	"strings"
	"testing"
)

func TestEnvironmentExtendsItsBaseAndMakesTargetsLocal(t *testing.T) {
	routes := `,"routing":{"proxy":"proxy","connect_network":"net","routes":{}}`
	deps := `,"dependencies":{"mq":{"local":"mq:1414","listen":19192,"env":{"MQ_URL":"tcp://{gateway}:{listen}/{MQ_QMGR}"},"dev":{"address":"MQ_ADDR"}},` +
		`"db":{"local":"mq:5432","listen":19193,"dev":{"address":"DB_ADDR"}}}`
	body := manifestWith(`{"values":["a.env"],"required":{"app":["BASE_KEY"]}}`, routes+deps)
	body = strings.Replace(body, `"environments":{"dev":{"values":["a.env"],"required":{"app":["BASE_KEY"]}}}`,
		`"environments":{"dev":{"values":["a.env"],"required":{"app":["BASE_KEY"]}},`+
			`"hybrid":{"extends":"dev","local":["mq"],"required":{"app":["HYBRID_KEY"]}}}`, 1)
	body = strings.Replace(body, `"app":{"group":"g","service":"app","uses":["mq"]}`, `"app":{"group":"g","service":"app","requires":["mq","db"]}`, 1)
	m, err := readJSON(t, body)
	if err != nil {
		t.Fatal(err)
	}
	dev, hybrid := m.Environments["dev"], m.Environments["hybrid"]
	if len(dev.Targets) != 2 || len(hybrid.Targets) != 1 || hybrid.Targets["db"].AddressVar != "DB_ADDR" || hybrid.Targets["mq"].AddressVar != "" {
		t.Fatalf("dev %v hybrid %v", dev.Targets, hybrid.Targets)
	}
	if !slices.Equal(hybrid.Values, []string{"a.env"}) || hybrid.Extends != "" || hybrid.Local != nil {
		t.Fatalf("%+v", hybrid)
	}
	if !slices.Equal(dev.Required["app"], []string{"BASE_KEY", "MQ_QMGR"}) {
		t.Fatalf("dev required %v", dev.Required["app"])
	}
	if !slices.Equal(hybrid.Required["app"], []string{"BASE_KEY", "HYBRID_KEY"}) { // MQ_QMGR is not asked for where mq is local
		t.Fatalf("hybrid required %v", hybrid.Required["app"])
	}
}

func TestEnvironmentExtendsErrors(t *testing.T) {
	for want, envs := range map[string]string{
		"unknown environment": `{"dev":{},"x":{"extends":"nope"}}`,
		"extends itself":      `{"dev":{"extends":"x"},"x":{"extends":"dev"}}`,
		"cannot be local":     `{"dev":{},"x":{"extends":"dev","local":["mq"]}}`,
		"local needs extends": `{"dev":{"local":["mq"]}}`,
	} {
		body := strings.Replace(baseManifest, `"environments":{"dev":%s}`, `"environments":`+envs, 1)
		if _, err := readJSON(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

func TestAlwaysIsInEverySelection(t *testing.T) {
	plain := func(extra string) string {
		return strings.Replace(manifestWith(`{}`, extra), `,"uses":["mq"]`, "", 1)
	}
	m, err := readJSON(t, plain(`,"always":["proxy"],"selections":{"s":["app"]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range [][]string{{"s"}, {"app"}} {
		roots, err := m.Roots(input)
		if err != nil || !slices.Contains(roots, "proxy") {
			t.Errorf("%v -> %v %v", input, roots, err)
		}
	}
	if _, err := readJSON(t, plain(`,"always":["ghost"]`)); err == nil {
		t.Fatal("an unknown always component must be refused")
	}
}

func TestBindingsHaveDefaultsPerConsumerEnvAndVolumes(t *testing.T) {
	routes := `,"routing":{"proxy":"proxy","connect_network":"net","routes":{}}`
	dep := `,"dependencies":{"mq":{"local":"mq:1414","listen":19192,"env":{"HOST":"{gateway}","CHANNEL":"{MQ_CHANNEL:DEV.APP}"},` +
		`"env_for":{"other":{"ONLY_OTHER":"{OTHER_KEY}"}},"volumes":["{TRUST_DIR:../trust}:/trust:ro"],"dev":{"address":"MQ_ADDR"}}}`
	body := strings.Replace(manifestWith(`{}`, routes+dep), `"app":{"group":"g","service":"app","uses":["mq"]}`,
		`"app":{"group":"g","service":"app","requires":["mq"]},"other":{"group":"g","service":"other"}`, 1)
	m, err := readJSON(t, body)
	if err != nil {
		t.Fatal(err)
	}
	got := string((Engine{Manifest: m, Env: "dev"}).generatedOverride("g"))
	for _, want := range []string{`"CHANNEL": "${MQ_CHANNEL:-DEV.APP}"`, `"ONLY_OTHER": "${OTHER_KEY:-}"`, `"${TRUST_DIR:-../trust}:/trust:ro"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	other := got[strings.Index(got, `"other"`):]
	if strings.Count(got, "ONLY_OTHER") != 1 || strings.Contains(other, "CHANNEL") || strings.Contains(other, "trust") { // shared env/volumes: requirers only
		t.Errorf("env_for must reach only its component: %s", got)
	}
	dev := m.Environments["dev"].Required
	if !slices.Equal(dev["other"], []string{"OTHER_KEY"}) || len(dev["app"]) != 0 { // a placeholder with a default is not asked for
		t.Fatalf("required = %v", dev)
	}
	if _, err := readJSON(t, strings.Replace(body, `"other":{"ONLY_OTHER"`, `"ghost":{"X"`, 1)); err == nil {
		t.Fatal("env_for with an unknown component must be refused")
	}
}
