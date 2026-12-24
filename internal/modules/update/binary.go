package update

// Per-platform publishing (docs/HUB-OPS.md, update.binary): the hub keeps one gitsi per system and processor under
// <home>/bin/<os>-<arch>/, and a 2.0 edge asks for its own. <home>/gitsi.exe stays where 1.x edges look for it.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

const binaryOp = "update.binary"

type binaryArgs struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

type binaryResult struct {
	Path   string `json:"path"`   // on the hub, for scp
	SHA256 string `json:"sha256"` // lowercase hex
	Size   int64  `json:"size"`
}

// platformPart is a system or processor name as Go spells it: it becomes a folder name.
var platformPart = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

// HubOps are the operations the hub serves for this module.
func (mod) HubOps() []module.HubOp {
	return []module.HubOp{{Name: binaryOp, Run: hubBinary}}
}

// exeName is gitsi's file name on a system.
func exeName(goos string) string {
	if goos == "windows" {
		return "gitsi.exe"
	}
	return "gitsi"
}

// platformPath is where the hub keeps the gitsi for goos/goarch, under its home.
func platformPath(home, goos, goarch string) string {
	return path.Join(home, "bin", goos+"-"+goarch, exeName(goos))
}

// hubBinary is update.binary on the hub: the gitsi it publishes for the edge's system and processor. An arm64 Windows or macOS
// edge also gets the amd64 one, which it runs through emulation. For the hub's own platform, <home>/gitsi.exe comes first: it is
// the one watch announces, and the only one that setup hub and move here publish; the other may be older.
func hubBinary(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a binaryArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	if !platformPart.MatchString(a.OS) || !platformPart.MatchString(a.Arch) {
		return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: "invalid system or processor name"}
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	arches := []string{a.Arch}
	if a.Arch == "arm64" && (a.OS == "windows" || a.OS == "darwin") {
		arches = append(arches, "amd64")
	}
	var candidates []string
	for _, arch := range arches {
		if a.OS == runtime.GOOS && arch == runtime.GOARCH {
			candidates = append(candidates, lay.Binary)
		}
		candidates = append(candidates, platformPath(lay.Home, a.OS, arch))
	}
	for _, p := range candidates {
		st, err := os.Stat(filepath.FromSlash(p))
		if err != nil {
			continue
		}
		sum, err := install.FileSHA256(filepath.FromSlash(p))
		if err != nil {
			return nil, err
		}
		return binaryResult{Path: p, SHA256: sum, Size: st.Size()}, nil
	}
	return nil, fault.New(fault.HubBinary, fmt.Sprintf("the hub publishes no gitsi for %s/%s", a.OS, a.Arch),
		"on the hub: gitsi update -publish, adding a gitsi built for that system: gitsi update -publish <file>")
}

// publishPlatforms publishes this gitsi and each extra one in the hub's per-platform folders, each where its header says it
// runs. It returns one line per binary.
func publishPlatforms(home, self string, extra []string) ([]string, error) {
	var lines []string
	for i, src := range append([]string{self}, extra...) {
		goos, goarch := runtime.GOOS, runtime.GOARCH
		if i > 0 {
			var err error
			if goos, goarch, err = platformOf(src); err != nil {
				return lines, fmt.Errorf("%s: %w", src, err)
			}
		}
		dst := platformPath(home, goos, goarch)
		sum, err := install.PublishSelf(src, filepath.FromSlash(dst))
		if err != nil {
			return lines, err
		}
		lines = append(lines, fmt.Sprintf("Published for %s/%s: %s (SHA256 %s)", goos, goarch, dst, progress.ShortDigest(sum)))
	}
	return lines, nil
}

// platformOf reads which system and processor an executable is built for, from its header.
func platformOf(file string) (string, string, error) {
	for _, goos := range []string{"windows", "linux", "darwin"} {
		if arch, err := archOf(file, goos); err == nil && arch != "" {
			return goos, arch, nil
		}
	}
	return "", "", errors.New("it is not a Windows, Linux or macOS executable for amd64 or arm64")
}

// validSum returns hash in lowercase when it is a SHA256 in hexadecimal, otherwise "" (G01).
func validSum(hash string) string {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if b, err := hex.DecodeString(hash); err != nil || len(b) != 32 {
		return ""
	}
	return hash
}
