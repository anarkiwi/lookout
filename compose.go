package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type compose struct{}

func canonicalRef(ref string) string {
	first, _, slash := strings.Cut(ref, "/")
	if !slash {
		return "docker.io/library/" + ref
	}
	if first == "index.docker.io" {
		ref = strings.TrimPrefix(ref, "index.")
	} else if !strings.ContainsAny(first, ".:") && first != "localhost" {
		return "docker.io/" + ref
	}
	if path, ok := strings.CutPrefix(ref, "docker.io/"); ok && !strings.Contains(path, "/") {
		return "docker.io/library/" + path
	}
	return ref
}

func matchesTag(ref, tagged string) bool {
	image := canonicalRef(ref)
	return image == canonicalRef(tagged) || image+":latest" == canonicalRef(tagged)
}

type serviceConfig struct {
	Image       string
	Labels      map[string]string
	Healthcheck *struct {
		Test    []string
		Disable bool
	}
}

func (c serviceConfig) allowed() bool {
	for _, key := range []string{"lookout.enable", "com.centurylinklabs.watchtower.enable", "com.nickfedor.watchtower.enable"} {
		if strings.EqualFold(strings.TrimSpace(c.Labels[key]), "false") {
			return false
		}
	}
	return true
}

type instance struct {
	Config serviceConfig
	Image  string
	State  struct {
		Status string
		Health struct{ Status string }
	}
}

func dockerOutput(ctx context.Context, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("docker %s: %w", args[0], err)
	}
	return out, nil
}

func inspectDocker[T any](ctx context.Context, kind, id string) (T, error) {
	var data T
	raw, err := dockerOutput(ctx, kind, "inspect", "--format", "{{json .}}", id)
	if err != nil {
		return data, err
	}
	err = json.Unmarshal(raw, &data)
	return data, err
}

func projectArgs(s Service, args ...string) []string {
	return append([]string{"compose", "-p", s.Project, "-f", s.File}, args...)
}

func managedInstance(ctx context.Context, s Service, allowMissing bool) (instance, error) {
	var zero instance
	raw, err := dockerOutput(ctx, projectArgs(s, "ps", "--all", "--quiet", s.Name)...)
	if err != nil {
		return zero, err
	}
	ids := strings.Fields(string(raw))
	if len(ids) == 0 && allowMissing {
		return zero, nil
	}
	if len(ids) != 1 {
		return zero, fmt.Errorf("expected one %s container, got %d", s.Name, len(ids))
	}
	c, err := inspectDocker[instance](ctx, "container", ids[0])
	if err != nil {
		return zero, err
	}
	labels := c.Config.Labels
	ref := canonicalRef(c.Config.Image)
	repo, digest, pinned := strings.Cut(ref, "@")
	matches := matchesTag(ref, s.Image) || (pinned && repo == canonicalRef(repository(s.Image)) && digestPattern.MatchString(digest))
	if !matches || !c.Config.allowed() || labels["com.docker.compose.project"] != s.Project ||
		labels["com.docker.compose.service"] != s.Name || strings.EqualFold(labels["com.docker.compose.oneoff"], "true") {
		return zero, errors.New("container is unmanaged, excluded or has an unexpected image")
	}
	return c, nil
}

func runningDigest(ctx context.Context, s Service, verify bool, candidate string) (string, error) {
	c, err := managedInstance(ctx, s, false)
	if err != nil {
		return "", err
	}
	if c.State.Status != "running" || (verify && s.Probe == "" && c.State.Health.Status != "healthy") {
		return "", errors.New("service is not running or failed health verification")
	}
	image, err := inspectDocker[struct{ RepoDigests []string }](ctx, "image", c.Image)
	if err != nil {
		return "", err
	}
	_, pin, _ := strings.Cut(c.Config.Image, "@")
	found := ""
	for _, ref := range image.RepoDigests {
		repo, digest, _ := strings.Cut(canonicalRef(ref), "@")
		if repo != canonicalRef(repository(s.Image)) || !digestPattern.MatchString(digest) || (pin != "" && pin != digest) {
			continue
		}
		if !verify && digest == candidate {
			return digest, nil
		}
		if verify && found != "" && found != digest {
			return "", errors.New("ambiguous image digests")
		}
		found = digest
	}
	if found == "" {
		return "", errors.New("no matching registry digest")
	}
	return found, nil
}

func trustedConfig(ctx context.Context, s Service) (serviceConfig, error) {
	var cfg struct{ Services map[string]serviceConfig }
	var zero serviceConfig
	raw, err := dockerOutput(ctx, projectArgs(s, "config", "--format", "json", s.Name)...)
	if err != nil {
		return zero, err
	}
	if err = json.Unmarshal(raw, &cfg); err != nil {
		return zero, err
	}
	c, ok := cfg.Services[s.Name]
	if !ok || !c.allowed() || !matchesTag(c.Image, s.Image) {
		return zero, errors.New("compose service is missing, excluded or has an unexpected image")
	}
	return c, nil
}

func (compose) Current(ctx context.Context, s Service, candidate string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.Timeout)*time.Second)
	defer cancel()
	if _, err := trustedConfig(ctx, s); err != nil {
		return "", err
	}
	return runningDigest(ctx, s, s.Mode != "monitor", candidate)
}

func prepareDeployment(ctx context.Context, s Service, digest string) error {
	if !digestPattern.MatchString(digest) || s.Timeout <= 0 || (s.Probe != "" && !filepath.IsAbs(s.Probe)) {
		return errors.New("invalid deployment digest, timeout or probe")
	}
	cfg, err := trustedConfig(ctx, s)
	if err != nil {
		return err
	}
	if _, err = managedInstance(ctx, s, true); err != nil {
		return err
	}
	ref := repository(s.Image) + "@" + digest
	type localImage struct{ Config serviceConfig }
	candidate, err := inspectDocker[localImage](ctx, "image", ref)
	if err != nil {
		if _, err = dockerOutput(ctx, "pull", "--quiet", ref); err != nil {
			return err
		}
		candidate, err = inspectDocker[localImage](ctx, "image", ref)
		if err != nil {
			return err
		}
	}
	if !candidate.Config.allowed() {
		return errors.New("image excludes automatic updates")
	}
	health := cfg.Healthcheck
	if health == nil {
		health = candidate.Config.Healthcheck
	}
	if s.Probe == "" && (health == nil || health.Disable || len(health.Test) == 0 || health.Test[0] == "NONE") {
		return errors.New("service requires a healthcheck or probe")
	}
	return nil
}

func (compose) Deploy(ctx context.Context, s Service, digest string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.Timeout)*time.Second)
	defer cancel()
	if err := prepareDeployment(ctx, s, digest); err != nil {
		return fmt.Errorf("%w: %w", errPreflight, err)
	}
	ref := repository(s.Image) + "@" + digest
	override, _ := json.Marshal(map[string]any{"services": map[string]any{s.Name: map[string]string{"image": ref}}})
	up := exec.CommandContext(ctx, "docker", projectArgs(s, "-f", "-", "up", "-d", "--no-deps", "--no-build", "--pull", "never", "--force-recreate", "--wait", "--wait-timeout", strconv.Itoa(s.Timeout), s.Name)...)
	up.Stdin = bytes.NewReader(override)
	if err := up.Run(); err != nil {
		return fmt.Errorf("compose up: %w", err)
	}
	if s.Probe != "" {
		if err := exec.CommandContext(ctx, s.Probe).Run(); err != nil {
			return fmt.Errorf("service probe: %w", err)
		}
	}
	actual, err := runningDigest(ctx, s, true, "")
	if err != nil {
		return err
	}
	if actual != digest {
		return errors.New("running digest differs from requested digest")
	}
	return nil
}
