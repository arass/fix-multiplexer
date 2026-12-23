package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Exercise the actual release steps with local fake Git and Docker commands.
// No registry, repository credentials, Git tags or Docker daemon are needed.
func TestReleaseWorkflow(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/publish-ghcr.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct{ ID, Run string }
		}
	}
	if err = yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	steps := map[string]string{}
	for _, step := range workflow.Jobs["publish"].Steps {
		steps[step.ID] = step.Run
	}
	if steps["release"] == "" || steps["publish"] == "" {
		t.Fatal("missing release steps")
	}
	if runtime.GOOS != "linux" {
		t.Skip("release steps run on Linux with Bash and GNU sort")
	}
	const mocks = `
git() {
  case "$1" in
    rev-parse) echo deadbeef ;;
    tag) printf '%s\n' v0.9.1 v0.10.0 v0.11.0-rc.1 v01.0.0 "$VERSION" ;;
    *) return 1 ;;
  esac
}
docker() {
  case "$1" in
    login) test "$(cat)" = fake ;;
    buildx)
      case "$STATUS" in
        missing) echo "ERROR: $4: not found"; return 1 ;;
        denied) echo "denied"; return 1 ;;
      esac ;;
    image) echo "$STATUS" ;;
    push) echo "${2##*:}" ;;
    tag|pull) ;;
    *) return 1 ;;
  esac
}
`
	for _, tc := range []struct {
		version, status, want string
		fail                  bool
	}{
		{"v0.10.0", "missing", "v0.10.0\nlatest", false},
		{"v0.9.1", "missing", "v0.9.1", false},
		{"v0.10.0", "deadbeef", "latest", false},
		{"v0.10.0", "different", "", true},
		{"v0.10.0", "denied", "", true},
		{"v01.0.0", "missing", "", true},
		{"v1.0.0-rc.1", "missing", "", true},
		{"main", "missing", "", true},
	} {
		t.Run(tc.version+"/"+tc.status, func(t *testing.T) {
			script := mocks + steps["release"] + "\nNEWEST=$(sed -n 's/^newest=//p' output)\n" + steps["publish"]
			cmd := exec.Command("bash", "-euo", "pipefail", "-c", script)
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"PATH=/usr/bin:/bin", "VERSION=" + tc.version, "STATUS=" + tc.status, "GITHUB_OUTPUT=output", "GITHUB_ACTOR=test", "GITHUB_REPOSITORY=Example/Test", "COMMIT=deadbeef", "GHCR_TOKEN=fake"}
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if (err != nil) != tc.fail || strings.TrimSpace(string(out)) != tc.want {
				t.Fatalf("pushes %q, error %v, stderr %q", out, err, stderr.String())
			}
		})
	}
}
