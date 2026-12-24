//go:build !windows && !linux

package remote

func adoptOrphans() {} // launchd buries them
