package devstack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const baseManifest = `"version":1,"project":"p","mode":"hub","compose":{"g":{"files":["c.yml"]}},` +
	`"components":{"proxy":{"kind":"infra","group":"g","service":"proxy"},"app":{"group":"g","service":"app","uses":["mq"]}},` +
	`"environments":{"dev":%s}`

func readJSON(t *testing.T, body string) (Manifest, error) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(name, []byte(`{"x-devstack":{`+body+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return Read(t.Context(), func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, nil
	}, name)
}

func manifestWith(env, extra string) string {
	return strings.Replace(baseManifest, "%s", env, 1) + extra
}

const targetJSON = `{"address_var":"MQ_ADDR","port":1414,"network":"net","protocol":"tcp","consumers":["app"]}`
const routing = `,"routing":{"proxy":"proxy","routes":%s}`

func TestDestinationExpandsToTheHandWrittenManifest(t *testing.T) {
	by := manifestWith(`{"targets":{"mq":`+targetJSON+`}}`, strings.Replace(routing, "%s", `{"mq":{"listen":19192,"local":"mq:1414"}}`, 1))
	by = strings.Replace(by, `"app":{`, `"mq":{"kind":"virtual"},"app":{`, 1)
	hand, err := readJSON(t, by)
	if err != nil {
		t.Fatal(err)
	}
	dest := manifestWith(`{}`, strings.Replace(routing, "%s", `{}`, 1)+
		`,"destinations":{"mq":{"local":"mq:1414","listen":19192,"envs":{"dev":`+targetJSON+`}}}`)
	got, err := readJSON(t, dest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, hand) {
		t.Fatalf("expanded manifest differs:\n got %#v\nwant %#v", got, hand)
	}
}

func TestDestinationErrors(t *testing.T) {
	envs := `{"targets":{"mq":` + targetJSON + `}}`
	cases := map[string]string{
		"declared twice: also in environments": manifestWith(envs, `,"destinations":{"mq":{"envs":{"dev":`+targetJSON+`}}}`),
		"unknown environment":                  manifestWith(`{}`, `,"destinations":{"mq":{"envs":{"qa":`+targetJSON+`}}}`),
		"no routing":                           manifestWith(`{}`, `,"destinations":{"mq":{"listen":1,"envs":{}}}`),
		"also in components":                   manifestWith(`{}`, `,"destinations":{"app":{"envs":{}}}`),
	}
	for want, body := range cases {
		if _, err := readJSON(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}
