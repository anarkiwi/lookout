package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Candidate struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}
type Service struct {
	Name     string `json:"name"`
	Image    string `json:"image"`
	Project  string `json:"project"`
	File     string `json:"file"`
	Mode     string `json:"mode,omitempty"`
	Approved string `json:"approved,omitempty"`
	Identity string `json:"identity,omitempty"`
	Issuer   string `json:"issuer,omitempty"`
	Probe    string `json:"probe,omitempty"`
	Timeout  int    `json:"timeout,omitempty"`
	Cooldown int    `json:"cooldown,omitempty"`
}

var (
	serviceName   = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$")
	projectName   = regexp.MustCompile("^[a-z0-9][a-z0-9_-]*$")
	digestPattern = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
)

func validName(name string) bool     { return serviceName.MatchString(name) }
func repository(image string) string { return image[:strings.LastIndexByte(image, ':')] }
func decode(r io.Reader, out any) error {
	const limit = 1 << 20
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if len(b) > limit {
		return errors.New("input exceeds 1 MiB")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}
func policy(r io.Reader) ([]Service, error) {
	var services []Service
	if err := decode(r, &services); err != nil {
		return nil, err
	}
	if len(services) == 0 {
		return nil, errors.New("empty policy")
	}
	seen := map[string]bool{}
	for i := range services {
		s := &services[i]
		if s.Mode == "" {
			s.Mode = "monitor"
		}
		if s.Timeout == 0 {
			s.Timeout = 120
		}
		if !validName(s.Name) || seen[s.Name] || !projectName.MatchString(s.Project) || !filepath.IsAbs(s.File) || (s.Probe != "" && !filepath.IsAbs(s.Probe)) || s.Timeout < 1 || s.Timeout > 3600 || s.Cooldown < 0 || s.Cooldown > 31536000 {
			return nil, fmt.Errorf("invalid or duplicate service %q", s.Name)
		}
		seen[s.Name] = true
		if err := validateImage(s.Image); err != nil {
			return nil, err
		}
		switch s.Mode {
		case "monitor":
		case "approved":
			if !digestPattern.MatchString(s.Approved) {
				return nil, fmt.Errorf("%s requires approved digest", s.Name)
			}
		case "signed":
			if s.Identity == "" || s.Issuer == "" {
				return nil, fmt.Errorf("%s requires signer and issuer", s.Name)
			}
		default:
			return nil, fmt.Errorf("unknown mode %q", s.Mode)
		}
		if s.Mode != "approved" && s.Approved != "" || s.Mode != "signed" && (s.Identity != "" || s.Issuer != "") {
			return nil, fmt.Errorf("unused trust settings on %s", s.Name)
		}
	}
	return services, nil
}

func candidates(r io.Reader, services []Service) (map[string]string, error) {
	var batch []Candidate
	if err := decode(r, &batch); err != nil {
		return nil, err
	}
	result := map[string]string{}
	for _, c := range batch {
		if result[c.Name] != "" || !digestPattern.MatchString(c.Digest) {
			return nil, errors.New("invalid or duplicate candidate")
		}
		result[c.Name] = c.Digest
	}
	if len(batch) != len(services) {
		return nil, errors.New("incomplete batch")
	}
	for _, s := range services {
		if result[s.Name] == "" {
			return nil, fmt.Errorf("missing candidate for %s", s.Name)
		}
	}
	return result, nil
}

func verify(ctx context.Context, s Service, digest string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	current, err := resolveTag(ctx, s.Image)
	if err != nil {
		return err
	}
	if current != digest {
		return errors.New("candidate no longer matches configured tag")
	}
	return exec.CommandContext(ctx, "cosign", "verify", "--certificate-identity", s.Identity, "--certificate-oidc-issuer", s.Issuer, repository(s.Image)+"@"+digest).Run()
}
