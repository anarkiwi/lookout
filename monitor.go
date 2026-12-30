package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func parseImage(image string) (name.Tag, error) {
	tag, err := name.NewTag(image, name.StrictValidation)
	if err != nil {
		return name.Tag{}, err
	}
	repo := tag.RepositoryStr()
	if tag.Scheme() != "https" || strings.EqualFold(tag.RegistryStr(), "localhost") ||
		strings.HasPrefix(tag.RegistryStr(), "-") ||
		path.Clean("/"+repo) != "/"+repo || strings.ContainsAny(tag.TagStr()[:1], ".-") {
		return name.Tag{}, fmt.Errorf("expected a tagged HTTPS registry image")
	}
	return tag, nil
}

func validateImage(image string) error {
	_, err := parseImage(image)
	return err
}

// Also enforce HTTPS on redirects and registry authentication challenges.
type registryTLS struct{ http.RoundTripper }

func (t registryTLS) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("refusing non-HTTPS registry request")
	}
	return t.RoundTripper.RoundTrip(req)
}

type watchTarget struct {
	service string
	tag     name.Tag
}

func (w *watchTarget) UnmarshalJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return fmt.Errorf("expected a watch target object")
	}
	// The default struct decoder folds case and accepts repeated keys.
	fields := make(map[string]string, 2)
	for d.More() {
		key, err := d.Token()
		if err != nil || (key != "name" && key != "image") {
			return fmt.Errorf("expected only name and image")
		}
		k := key.(string)
		if _, ok := fields[k]; ok {
			return fmt.Errorf("duplicate field %q", k)
		}
		var value string
		if err := d.Decode(&value); err != nil {
			return err
		}
		fields[k] = value
	}
	if !validName(fields["name"]) {
		return fmt.Errorf("invalid service name")
	}
	tag, err := parseImage(fields["image"])
	if err != nil {
		return fmt.Errorf("%s: %w", fields["name"], err)
	}
	w.service, w.tag = fields["name"], tag
	return nil
}

func resolveTag(ctx context.Context, image string) (string, error) {
	tag, err := parseImage(image)
	if err != nil {
		return "", err
	}
	return registryTLS{remote.DefaultTransport}.digest(ctx, tag)
}

func (t registryTLS) digest(ctx context.Context, tag name.Tag) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	desc, err := remote.Head(tag, remote.WithContext(ctx), remote.WithTransport(t))
	if err != nil {
		return "", err
	}
	if !digestPattern.MatchString(desc.Digest.String()) {
		return "", fmt.Errorf("expected a SHA-256 manifest digest")
	}
	if !desc.MediaType.IsImage() && !desc.MediaType.IsIndex() {
		return "", fmt.Errorf("invalid manifest type %q", desc.MediaType)
	}
	return desc.Digest.String(), nil
}

func monitor(ctx context.Context, input io.Reader, output io.Writer) error {
	return monitorRegistry(ctx, input, output, remote.DefaultTransport)
}

func monitorRegistry(ctx context.Context, input io.Reader, output io.Writer, transport http.RoundTripper) error {
	var targets []watchTarget
	if err := decode(input, &targets); err != nil {
		return err
	}
	if targets == nil {
		return fmt.Errorf("expected a single JSON array")
	}
	seen := make(map[string]bool, len(targets))
	for _, target := range targets {
		if seen[target.service] {
			return fmt.Errorf("duplicate service %q", target.service)
		}
		seen[target.service] = true
	}

	started := time.Now()
	results := make([]Candidate, len(targets))
	for i, target := range targets {
		fmt.Fprintf(os.Stderr, "[%d/%d +%s] checking %s\n", i+1, len(targets), time.Since(started).Round(time.Millisecond), target.service)
		digest, err := (registryTLS{transport}).digest(ctx, target.tag)
		if err != nil {
			return fmt.Errorf("%s: %w", target.service, err)
		}
		results[i] = Candidate{Name: target.service, Digest: digest}
	}
	return json.NewEncoder(output).Encode(results)
}
