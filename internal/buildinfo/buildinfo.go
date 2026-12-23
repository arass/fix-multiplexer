// Package buildinfo describes the running executable without consulting
// the host environment, a working directory or a Git installation.
package buildinfo

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

// Release builds set these strings with go build -ldflags -X.
var version, commit, builtAt string

type Info struct {
	Version, Commit, BuiltAt, GoVersion, Platform string
	Dirty                                         *bool // nil when the build did not record working tree state
}

func Current() Info {
	info, _ := debug.ReadBuildInfo()
	return resolve(version, commit, builtAt, info)
}

func resolve(release, revision, timestamp string, info *debug.BuildInfo) Info {
	b := Info{Version: release, Commit: revision, BuiltAt: timestamp,
		GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH}
	if b.Version == "" {
		b.Version = "dev"
	}
	if b.BuiltAt == "" {
		// vcs.time dates the commit, not this build.
		b.BuiltAt = "unknown"
	}
	if info != nil {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				if b.Commit == "" {
					b.Commit = setting.Value
				}
			case "vcs.modified":
				if setting.Value == "true" || setting.Value == "false" {
					modified := setting.Value == "true"
					b.Dirty = &modified
				}
			}
		}
	}
	if b.Commit == "" {
		b.Commit = "unknown"
	}
	return b
}

func (b Info) String() string {
	rev := b.Commit
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if b.Dirty != nil && *b.Dirty {
		rev += "-dirty"
	}
	return fmt.Sprintf("fix-multiplexer %s (%s) built_at=%s go=%s platform=%s",
		b.Version, rev, b.BuiltAt, b.GoVersion, b.Platform)
}
