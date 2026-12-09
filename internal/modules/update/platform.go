package update

import (
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"fmt"
	"runtime"
)

// checkBinary is checkPlatform; a variable so the tests that download text instead of an executable can skip it.
var checkBinary = checkPlatform

// checkPlatform refuses an executable this machine cannot run: the hub publishes its own binary, and a hub on another system or
// processor would otherwise leave the edge without a working gitsi.
func checkPlatform(path string) error {
	return checkFor(path, runtime.GOOS, runtime.GOARCH)
}

func checkFor(path, goos, goarch string) error {
	arch, err := archOf(path, goos)
	if err != nil {
		return fmt.Errorf("it is not a %s executable: %w", goos, err)
	}
	// Windows and macOS on arm64 run amd64 programs through emulation; the other way round never works
	if arch == goarch || (arch == "amd64" && goarch == "arm64" && (goos == "windows" || goos == "darwin")) {
		return nil
	}
	return fmt.Errorf("it is built for %s/%s and this machine is %s/%s", goos, arch, goos, goarch)
}

// archOf reads the processor an executable of the system goos is built for, from its header.
func archOf(path, goos string) (string, error) {
	switch goos {
	case "windows":
		f, err := pe.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		return map[uint16]string{pe.IMAGE_FILE_MACHINE_AMD64: "amd64", pe.IMAGE_FILE_MACHINE_ARM64: "arm64"}[f.Machine], nil
	case "darwin":
		f, err := macho.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		return map[macho.Cpu]string{macho.CpuAmd64: "amd64", macho.CpuArm64: "arm64"}[f.Cpu], nil
	default:
		f, err := elf.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		return map[elf.Machine]string{elf.EM_X86_64: "amd64", elf.EM_AARCH64: "arm64"}[f.Machine], nil
	}
}
