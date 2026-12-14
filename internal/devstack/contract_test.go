package devstack_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

func TestSelectionContract(t *testing.T) {
	m := devstack.Manifest{
		Components: map[string]devstack.Component{"api": {}, "worker": {}, "proxy": {}},
		Selections: map[string][]string{"default": {"api"}, "pair": {"worker", "api"}},
		Always:     []string{"proxy"},
	}
	for _, tc := range []struct{ name, input, want string }{
		{"default plus mandatory services", "", "api proxy"},
		{"explicit service replaces default", "worker", "proxy worker"},
		{"mandatory service requested twice", "proxy proxy", "proxy"},
		{"overlapping selections", "api pair default pair", "api proxy worker"},
		{"selection order does not matter", "pair default api", "api proxy worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roots, err := m.Roots(strings.Fields(tc.input))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(slices.Sorted(slices.Values(roots)), strings.Fields(tc.want)) {
				t.Fatalf("got %v, want %s", roots, tc.want)
			}
		})
	}
	if _, err := m.Roots([]string{"pair", "unknown"}); err == nil {
		t.Error("unknown service accepted alongside a valid selection")
	}
}

func TestPrivateInputContract(t *testing.T) {
	want := map[string]string{"TOKEN": "a=b#c", "CERT": "first\nsecond"}
	for name, input := range map[string]string{
		"json":           `{"TOKEN":"a=b#c","CERT":"first\nsecond"}`,
		"windows export": "\ufeff# lab\r\nexport TOKEN='a=b#c'\r\nCERT=\"first\\nsecond\"\r\n",
		"multiline":      "TOKEN=a=b#c\nCERT=\"first\nsecond\"",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := devstack.ParseValuesInput([]byte(input))
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, want) {
				t.Fatal("private values changed during parsing")
			}
		})
	}
}

func TestInvalidInputContract(t *testing.T) {
	for name, input := range map[string]string{
		"null":                `{"TOKEN":null}`,
		"number":              `{"TOKEN":12}`,
		"reserved JSON key":   `{"TOKEN":"canary","Path":"invalid"}`,
		"reserved dotenv key": "TOKEN=canary\ncompose_project_name=invalid",
		"docker context":      "DOCKER_CONTEXT=canary",
		"unterminated quote":  "TOKEN=\"canary",
		"missing assignment":  "TOKEN=canary\nbroken",
		"binary data":         "TOKEN=canary\x00",
		"invalid UTF-8":       "TOKEN=canary\xff",
	} {
		t.Run(name, func(t *testing.T) {
			values, err := devstack.ParseValuesInput([]byte(input))
			if err == nil || len(values) != 0 {
				t.Fatal("invalid input yielded usable configuration")
			}
			if strings.Contains(err.Error(), "canary") {
				t.Fatal("diagnostic exposed a private value")
			}
		})
	}
}
