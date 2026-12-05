package version //revive:disable-line:var-naming

import (
	"errors"
	"runtime/debug"
	"strings"
)

var (
	Repo       = ""
	Version    = "dev"
	CommitDate = ""
)

var ErrBuildDataNotReadable = errors.New("not able to read build data")

func Set() error {
	buildinfo, ok := debug.ReadBuildInfo()
	if !ok {
		return ErrBuildDataNotReadable
	}
	Repo = buildinfo.Main.Path
	// Release builds (GoReleaser, the container image) stamp Version and
	// CommitDate with -ldflags -X; those win. Otherwise fall back to what the
	// Go toolchain recorded (module version from the VCS tag, vcs.time).
	if CommitDate == "" {
		CommitDate = get(buildinfo, "vcs.time")
	}
	if Version == "dev" {
		if v := strings.Replace(buildinfo.Main.Version, "(devel)", "dev", 1); v != "" {
			Version = v
		}
	}

	return nil
}

func get(buildInfo *debug.BuildInfo, key string) string {
	for _, setting := range buildInfo.Settings {
		if setting.Key == key {
			return setting.Value
		}
	}
	return ""
}
