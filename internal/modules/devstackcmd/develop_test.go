package devstackcmd

import (
	"encoding/xml"
	"os"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

func TestMain(m *testing.M) { testhome.Run(m) }

func TestIntelliJAttachUsesLastDebugPortAndPreservesUserFiles(t *testing.T) {
	dir := t.TempDir()
	file, err := writeIdeaAttach(dir, "my-shop", "orders-api", 50321)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeIdeaAttach(dir, "my-shop", "orders-api", 50322); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Component string `xml:"name,attr"`
		Config    struct {
			Type    string `xml:"type,attr"`
			Name    string `xml:"name,attr"`
			Options []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"option"`
		} `xml:"configuration"`
	}
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	options := map[string]string{}
	for _, option := range parsed.Config.Options {
		options[option.Name] = option.Value
	}
	if parsed.Component != "ProjectRunConfigurationManager" || parsed.Config.Type != "Remote" ||
		parsed.Config.Name != "Gitsi my-shop orders-api" || options["HOST"] != "127.0.0.1" ||
		options["PORT"] != "50322" || options["SERVER_MODE"] != "false" || options["USE_SOCKET_TRANSPORT"] != "true" {
		t.Fatalf("unexpected IntelliJ attach configuration: %s", raw)
	}
	const userConfig = "<component name=\"ProjectRunConfigurationManager\" />"
	if err := os.WriteFile(file, []byte(userConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeIdeaAttach(dir, "my-shop", "orders-api", 50323); err == nil {
		t.Fatal("a user-created IntelliJ configuration was accepted for replacement")
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != userConfig {
		t.Fatalf("user configuration changed: %s (%v)", data, err)
	}
}
