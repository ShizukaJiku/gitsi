package devstack

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

// containerProxy is the proxy as a build container reaches it: Docker Desktop forwards host.docker.internal to the loopback.
func (e Engine) containerProxy() string {
	return strings.Replace(e.Proxy, "@127.0.0.1:", "@host.docker.internal:", 1)
}

// proxyBuildArgs hands the proxy to an image build. Docker keeps its predefined proxy arguments out of the image's history
// and cache key.
func (e Engine) proxyBuildArgs() []string {
	if e.Proxy == "" {
		return nil
	}
	var args []string
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		args = append(args, "--build-arg", name+"="+e.containerProxy())
	}
	return args
}

// proxyEnv hands the proxy to a build command on this machine.
func (e Engine) proxyEnv(env map[string]string) {
	if e.Proxy == "" {
		return
	}
	env["HTTP_PROXY"], env["HTTPS_PROXY"], env["NO_PROXY"] = e.Proxy, e.Proxy, "localhost,127.0.0.1"
	if u, err := url.Parse(e.Proxy); err == nil && u.User != nil {
		env["BUILD_PROXY_PASSWORD"], _ = u.User.Password() // hides it wherever a failure quotes it (failureCause)
	}
}

// mavenProxySettings writes the installation's global settings (mirrors, profiles) with the proxy added, because Maven ignores
// the proxy variables and -gs replaces that file for the build. The caller removes the file.
func (e Engine) mavenProxySettings() (string, error) {
	u, err := url.Parse(e.Proxy)
	if err != nil || u.User == nil {
		return "", errors.New("invalid build proxy")
	}
	password, _ := u.User.Password()
	var proxies strings.Builder
	for _, protocol := range []string{"http", "https"} {
		fmt.Fprintf(&proxies, "<proxy><id>gitsi-%s</id><active>true</active><protocol>%s</protocol><host>%s</host><port>%s</port>"+
			"<username>%s</username><password>%s</password><nonProxyHosts>localhost|127.0.0.1</nonProxyHosts></proxy>",
			protocol, protocol, u.Hostname(), u.Port(), u.User.Username(), password)
	}
	if home, err := os.UserHomeDir(); err == nil {
		// -gs replaces only the installation's file: the user's own is read before it, and its proxy wins
		own := filepath.Join(home, ".m2", "settings.xml")
		if data, err := os.ReadFile(own); err == nil && activeMavenProxy(data) {
			e.report("Warning: " + own + " declares a proxy, which Maven uses instead of the build proxy: turn it off (<active>false</active>) if the build cannot reach a destination")
		}
	}
	base, _ := os.ReadFile(mavenGlobalSettings())
	doc := addMavenProxies(string(base), proxies.String())
	f, err := os.CreateTemp(e.Work, "maven-proxy-*.xml")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(doc)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// mavenGlobalSettings is the installation's conf/settings.xml ("" when Maven's home is not known): M2_HOME or MAVEN_HOME, else
// the folder above the mvn on the PATH. A variable so tests can point it elsewhere.
var mavenGlobalSettings = func() string {
	home := cmp.Or(os.Getenv("M2_HOME"), os.Getenv("MAVEN_HOME"))
	if home == "" {
		mvn, err := exec.LookPath("mvn")
		if err != nil {
			return ""
		}
		if real, err := filepath.EvalSymlinks(mvn); err == nil {
			mvn = real
		}
		home = filepath.Dir(filepath.Dir(mvn))
	}
	return filepath.Join(home, "conf", "settings.xml")
}

// addMavenProxies puts the proxy elements into a settings document: inside its own <proxies> if it has one, else in a new one
// before </settings>. The XML is walked, not searched, because the stock file carries a commented <proxies> example. A document
// that is empty or does not parse becomes just the proxies (what the build had before merging).
func addMavenProxies(doc, proxies string) string {
	plain := "<settings><proxies>" + proxies + "</proxies></settings>\n"
	d := xml.NewDecoder(strings.NewReader(doc))
	depth := 0
	for {
		at := d.InputOffset()
		tok, err := d.Token()
		if err != nil {
			return plain
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "proxies" && depth == 2 {
				// first: Maven takes the first active proxy that matches the protocol
				open := d.InputOffset()
				if strings.HasSuffix(doc[:open], "/>") {
					return doc[:open-2] + ">" + proxies + "</proxies>" + doc[open:]
				}
				return doc[:open] + proxies + doc[open:]
			}
		case xml.EndElement:
			depth--
			if t.Name.Local == "settings" && depth == 0 {
				return doc[:at] + "<proxies>" + proxies + "</proxies>" + doc[at:]
			}
		}
	}
}

// activeMavenProxy reports whether a settings document declares a proxy Maven would use.
func activeMavenProxy(doc []byte) bool {
	var settings struct {
		Proxies []struct {
			Active string `xml:"active"`
		} `xml:"proxies>proxy"`
	}
	if xml.Unmarshal(doc, &settings) != nil {
		return false
	}
	for _, p := range settings.Proxies {
		if strings.TrimSpace(p.Active) != "false" {
			return true
		}
	}
	return false
}

// trustedCAFiles lists the certificates the hub's administrator placed by hand in the gateway's proxy-ca folder: gitsi never
// writes there. Company network gear (a TLS-inspecting proxy, an internal CA) in the path to an offered destination can show
// a certificate the JDK does not already trust; this folder is where the hub is told to trust it too, without touching
// Windows or the JDK installation. No folder or no files: no CAs, same as today.
func trustedCAFiles() ([]string, error) {
	opts, err := gateway.LocalOptions()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(opts.Directory, "proxy-ca")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && (strings.HasSuffix(name, ".cer") || strings.HasSuffix(name, ".crt") || strings.HasSuffix(name, ".pem")) {
			files = append(files, filepath.Join(dir, name))
		}
	}
	slices.Sort(files)
	return files, nil
}

// javaTrustStore gives a Maven build a copy of the JDK's own trust store with trustedCAFiles added, so the JVM's TLS trusts
// them for this build only. The caller removes it. No JDK, no CA files, or BuildHosts not in use: "", a no-op, nil.
func (e Engine) javaTrustStore(ctx context.Context, jdk string) (string, func(), error) {
	none := func() {}
	if jdk == "" {
		return "", none, nil
	}
	cas, err := trustedCAFiles()
	if err != nil || len(cas) == 0 {
		return "", none, err
	}
	dest, err := os.CreateTemp(e.Work, "cacerts-*")
	if err != nil {
		return "", none, err
	}
	dest.Close()
	store := filepath.Join(jdk, "lib", "security", "cacerts")
	if _, err := os.Stat(store); err != nil {
		store = filepath.Join(jdk, "jre", "lib", "security", "cacerts") // Java 8
	}
	if err := stageJar(store, dest.Name()); err != nil { // a plain byte copy, despite the name
		os.Remove(dest.Name())
		return "", none, fmt.Errorf("copy the JDK trust store: %w", err)
	}
	keytool := filepath.Join(jdk, "bin", "keytool")
	if runtime.GOOS == "windows" {
		keytool += ".exe"
	}
	for i, ca := range cas {
		args := []string{keytool, "-importcert", "-noprompt", "-keystore", dest.Name(), "-storepass", "changeit",
			"-alias", "gitsi-proxy-" + strconv.Itoa(i), "-file", ca}
		if _, err := e.Run(ctx, e.Work, nil, nil, args...); err != nil {
			os.Remove(dest.Name())
			return "", none, fmt.Errorf("import %s into the build trust store: %w", filepath.Base(ca), err)
		}
	}
	return dest.Name(), func() { os.Remove(dest.Name()) }, nil
}
