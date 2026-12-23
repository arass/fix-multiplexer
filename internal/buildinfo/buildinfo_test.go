package buildinfo

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestBuildIdentity(t *testing.T) {
	const sha = "1234567890abcdef1234567890abcdef12345678"
	const stamp = "2026-01-01T01:02:03Z"
	vcs := func(modified string) *debug.BuildInfo {
		return &debug.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: sha}, {Key: "vcs.modified", Value: modified},
			{Key: "vcs.time", Value: "2025-12-01T00:00:00Z"},
		}}
	}
	for _, tc := range []struct {
		name, version, commit, built string
		info                         *debug.BuildInfo
		prefix                       string
	}{
		{"release", "v1.2.3", sha, stamp, nil, "v1.2.3 (1234567890ab) built_at=" + stamp},
		{"clean", "", "", "", vcs("false"), "dev (1234567890ab) built_at=unknown"},
		{"modified", "", "", "", vcs("true"), "dev (1234567890ab-dirty) built_at=unknown"},
		{"archive", "", "", "", nil, "dev (unknown) built_at=unknown"},
		{"explicit", "v1.2.3", "abcdef0", "", vcs("true"), "v1.2.3 (abcdef0-dirty) built_at=unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := resolve(tc.version, tc.commit, tc.built, tc.info)
			if !strings.HasPrefix(b.String(), "fix-multiplexer "+tc.prefix+" go=") || b.GoVersion == "" || b.Platform == "" {
				t.Fatalf("unexpected version %q", b)
			}
			if tc.info == nil && b.Dirty != nil || tc.info != nil && b.Dirty == nil {
				t.Fatal("incorrect working tree status")
			}
			if tc.commit == sha && b.Commit != sha {
				t.Fatal("lost full commit")
			}
		})
	}
}
