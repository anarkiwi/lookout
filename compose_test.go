package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var testPin = "sha256:" + strings.Repeat("f", 64)

func fakeCompose(t *testing.T) Service {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin")
	t.Setenv("TRACE", dir+"/trace")
	t.Setenv("DIGEST", testPin)
	script := `#!/bin/sh
set -eu
echo "$*" >> "$TRACE"
case "$*" in
    "compose -p prod -f /srv/site.yml config --format json api")
        printf '{"services":{"api":{"image":"%s","labels":{%s}}}}' "${CONFIG_IMAGE-nginx:stable}" "${LABEL-}" ;;
    "compose -p prod -f /srv/site.yml ps --all --quiet api")
        if test -e "$TRACE.up"; then echo cid; else echo "${IDS-cid}"; fi ;;
    "container inspect --format {{json .}} cid")
        image=nginx:stable
        status=${STATUS-running}
        if test -e "$TRACE.up"; then image="docker.io/library/nginx@$DIGEST"; status=running; fi
        printf '{"Config":{"Image":"%s","Labels":{"com.docker.compose.project":"%s","com.docker.compose.service":"api"%s}},"Image":"iid","State":{"Status":"%s","Health":{"Status":"%s"}}}' "${IMAGE-$image}" "${PROJECT-prod}" "${EXTRA-}" "$status" "${HEALTH-healthy}" ;;
    "image inspect --format {{json .}} iid")
        printf '{"RepoDigests":["other/app@%s","%s@%s"%s]}' "$DIGEST" "${REPO-nginx}" "${ACTUAL-$DIGEST}" "${ALSO-}" ;;
    "pull --quiet docker.io/library/nginx@$DIGEST") test -z "${PULL_FAIL-}" && touch "$TRACE.pull" ;;
    "image inspect --format {{json .}} docker.io/library/nginx@$DIGEST")
        test -n "${LOCAL-}" || test -e "$TRACE.pull"
        printf '{"Config":{"Healthcheck":{"Test":["%s","check"]},"Labels":{%s}}}' "${CHECK-CMD}" "${CANDIDATE_LABEL-}" ;;
    "compose -p prod -f /srv/site.yml -f - up -d --no-deps --no-build --pull never --force-recreate --wait --wait-timeout 10 api")
        cat > "$TRACE.up"
        test -z "${UP_FAIL-}" ;;
    *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return Service{Name: "api", Project: "prod", File: "/srv/site.yml", Image: "docker.io/library/nginx:stable", Timeout: 10, Mode: "approved"}
}

func TestComposeCurrent(t *testing.T) {
	s := fakeCompose(t)
	a := compose{}
	for _, repo := range []string{"nginx", "library/nginx", "docker.io/nginx", "index.docker.io/library/nginx"} {
		t.Setenv("REPO", repo)
		if d, err := a.Current(t.Context(), s, testPin); err != nil || d != testPin {
			t.Fatalf("%s: %s, %v", repo, d, err)
		}
	}
	for _, tc := range []struct{ key, value string }{
		{"IDS", ""}, {"IDS", "cid second"}, {"IDS", "other"}, {"STATUS", "exited"}, {"PROJECT", "dev"},
		{"IMAGE", "nginx:edge"}, {"IMAGE", "ghcr.io/user/nginx@" + testPin}, {"CONFIG_IMAGE", "nginx:dev"},
		{"LABEL", `"lookout.enable":"false"`}, {"EXTRA", `,"com.centurylinklabs.watchtower.enable":"FALSE"`},
		{"EXTRA", `,"com.nickfedor.watchtower.enable":"false"`}, {"EXTRA", `,"com.docker.compose.oneoff":"True"`},
		{"HEALTH", "unhealthy"}, {"REPO", "other/nginx"}, {"ACTUAL", "sha256:bad"},
		{"ALSO", `,"nginx@sha256:` + strings.Repeat("1", 64) + `"`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if d, err := a.Current(t.Context(), s, testPin); err == nil || d != "" {
				t.Fatalf("accepted %q", tc.value)
			}
		})
	}
	s.Mode = "monitor"
	t.Setenv("HEALTH", "")
	if _, err := a.Current(t.Context(), s, testPin); err != nil {
		t.Fatal(err)
	}
}

func TestComposeDeploy(t *testing.T) {
	for _, mode := range []string{"running", "exited", "missing", "probe"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeCompose(t)
			switch mode {
			case "exited":
				t.Setenv("STATUS", mode)
				t.Setenv("LOCAL", "yes")
				t.Setenv("PULL_FAIL", "yes")
			case "missing":
				t.Setenv("IDS", "")
			case "probe":
				t.Setenv("CHECK", "NONE")
				t.Setenv("HEALTH", "")
				s.Probe = "/bin/true"
			}
			if err := (compose{}).Deploy(t.Context(), s, testPin); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(os.Getenv("TRACE") + ".up")
			if err != nil {
				t.Fatal(err)
			}
			var patch struct {
				Services map[string]struct{ Image string }
			}
			if err = json.Unmarshal(raw, &patch); err != nil || len(patch.Services) != 1 || patch.Services["api"].Image != "docker.io/library/nginx@"+testPin {
				t.Fatalf("invalid override: %s", raw)
			}
		})
	}
}

func TestComposeRefusesUnsafeDeploy(t *testing.T) {
	for _, tc := range []struct {
		key, value string
		changed    bool
	}{
		{"CONFIG_IMAGE", "wrong", false}, {"PROJECT", "wrong", false}, {"PULL_FAIL", "yes", false},
		{"CHECK", "NONE", false}, {"CANDIDATE_LABEL", `"lookout.enable":"false"`, false},
		{"PROBE", "relative", false}, {"PROBE", "/bin/false", true},
		{"UP_FAIL", "yes", true}, {"HEALTH", "unhealthy", true}, {"ACTUAL", "sha256:" + strings.Repeat("a", 64), true},
	} {
		t.Run(tc.key, func(t *testing.T) {
			s := fakeCompose(t)
			if tc.key == "PROBE" {
				s.Probe = tc.value
			} else {
				t.Setenv(tc.key, tc.value)
			}
			if err := (compose{}).Deploy(t.Context(), s, testPin); err == nil || errors.Is(err, errPreflight) == tc.changed {
				t.Fatalf("unexpected result: %v", err)
			}
			if _, err := os.Stat(os.Getenv("TRACE") + ".up"); (err == nil) != tc.changed {
				t.Fatalf("unexpected recreation: %v", err)
			}
		})
	}
}

func TestMonitorAliases(t *testing.T) {
	s := fakeCompose(t)
	s.Image = "docker.io/library/nginx:latest"
	t.Setenv("CONFIG_IMAGE", "nginx")
	t.Setenv("IMAGE", "nginx:latest")
	t.Setenv("ALSO", `,"nginx@`+baseDigest+`","nginx@`+newDigest+`"`)
	a := compose{}
	if _, err := a.Current(t.Context(), s, testPin); err == nil {
		t.Fatal("ambiguous rollback accepted")
	}
	s.Mode = "monitor"
	for _, d := range []string{testPin, baseDigest, newDigest} {
		if got, err := a.Current(t.Context(), s, d); err != nil || got != d {
			t.Fatalf("%s: %s %v", d, got, err)
		}
	}
	t.Setenv("IMAGE", "nginx")
	unknown := "sha256:" + strings.Repeat("c", 64)
	if got, err := a.Current(t.Context(), s, unknown); err != nil || got == unknown {
		t.Fatal(got, err)
	}
	s.Image = "docker.io/library/nginx:stable"
	if _, err := a.Current(t.Context(), s, testPin); err == nil {
		t.Fatal("implicit tag matched stable")
	}
}
