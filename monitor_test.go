package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestValidateImage(t *testing.T) {
	if _, err := resolveTag(t.Context(), "untagged"); err == nil {
		t.Fatal("resolved an invalid image")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := resolveTag(ctx, "registry.example/app:latest"); !errors.Is(err, context.Canceled) {
		t.Errorf("expected cancelled lookup, got %v", err)
	}
	for _, image := range []string{"ghcr.io/example/app:v1", "docker.io/library/nginx:latest", "registry.example:5443/hello:2.0"} {
		if err := validateImage(image); err != nil {
			t.Errorf("%q: %v", image, err)
		}
	}
	for _, image := range []string{"app:latest", "user/app:latest", "ghcr.io/example/app", "localhost:5000/app:v1", "localhost/app:v1", "registry.example/app:-bad", "-registry.example/app:v1", "192.168.0.1/app:v1", "ghcr.io/../app:v1", "ghcr.io/example/app:v1@sha256:abc"} {
		if err := validateImage(image); err == nil {
			t.Errorf("accepted %q", image)
		}
	}
}

const watchOne = `{"name":"api","image":"registry.example/group/api:stable"}`

func TestMonitorStrict(t *testing.T) {
	for _, input := range []string{
		"", "null", "{}", "[null]", "[{}]", "[1]", "[{},", "[{}]{}",
		"[] true", "[{\"name\":1}]", "[" + watchOne + "," + watchOne + "]",
		`[{"name":"bad name","image":"registry.example/app:latest"}]`,
		`[{"name":"api","image":"app"}]`,
		`[{"name":"api","image":"registry.example/app:v1","extra":true}]`,
		`[{"Name":"api","image":"registry.example/app:v1"}]`,
		`[{"name":"api","name":"other","image":"registry.example/app:v1"}]`,
	} {
		var out bytes.Buffer
		if err := monitor(t.Context(), strings.NewReader(input), &out); err == nil || out.Len() != 0 {
			t.Errorf("accepted %q, output %q", input, &out)
		}
	}
}

type mockRegistry func(*http.Request) (*http.Response, error)

func (m mockRegistry) RoundTrip(req *http.Request) (*http.Response, error) { return m(req) }

func registryFixture(t *testing.T, digest string) mockRegistry {
	return mockRegistry(func(req *http.Request) (*http.Response, error) {
		if _, ok := req.Context().Deadline(); !ok {
			t.Fatal("unbounded lookup")
		}
		res := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: req}
		if req.URL.Host != "registry.example" || req.URL.Scheme != "https" {
			t.Fatalf("unexpected request: %s", req.URL)
		}
		if req.URL.Path == "/v2/" {
			return res, nil
		}
		if req.Method != http.MethodHead || !strings.Contains(req.Header.Get("Accept"), string(types.OCIImageIndex)) {
			t.Fatalf("expected index HEAD request, got %s %v", req.Method, req.Header)
		}
		res.ContentLength = 100
		res.Header.Set("Content-Type", string(types.OCIImageIndex))
		res.Header.Set("Docker-Content-Digest", digest)
		switch req.URL.Path {
		case "/v2/group/api/manifests/stable":
		case "/v2/group/api/manifests/no-digest":
			res.Header.Del("Docker-Content-Digest")
		case "/v2/group/api/manifests/sha512":
			res.Header.Set("Docker-Content-Digest", "sha512:"+strings.Repeat("a", 128))
		case "/v2/group/api/manifests/other":
			res.Header.Set("Content-Type", "text/html")
		case "/v2/group/api/manifests/redirect":
			res.StatusCode = http.StatusFound
			res.Header.Set("Location", "http://other.example/insecure")
		default:
			t.Fatalf("unexpected request %s", req.URL)
		}
		return res, nil
	})
}

func TestMonitorRegistry(t *testing.T) {
	digest := baseDigest
	registry := registryFixture(t, digest)
	var out bytes.Buffer
	if err := monitorRegistry(t.Context(), strings.NewReader("["+watchOne+"]"), &out, registry); err != nil {
		t.Fatal(err)
	}
	if want := `[{"name":"api","digest":"` + digest + `"}]` + "\n"; out.String() != want {
		t.Errorf("got %s, want %s", &out, want)
	}
	for _, tag := range []string{"no-digest", "other", "redirect", "sha512"} {
		input := "[" + watchOne + `,{"name":"web","image":"registry.example/group/api:` + tag + `"}]`
		out.Reset()
		if err := monitorRegistry(t.Context(), strings.NewReader(input), &out, registry); err == nil || out.Len() != 0 {
			t.Errorf("expected atomic failure for %q, got %q", tag, &out)
		}
	}
	if err := monitor(t.Context(), strings.NewReader("[]"), io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestVerify(t *testing.T) {
	previous := remote.DefaultTransport
	t.Cleanup(func() { remote.DefaultTransport = previous })
	remote.DefaultTransport = registryFixture(t, newDigest)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	s := Service{Image: "registry.example/group/api:stable", Issuer: "https://issuer.example", Identity: "publisher"}
	script := `#!/bin/sh
test "$*" = "verify --certificate-identity publisher --certificate-oidc-issuer https://issuer.example registry.example/group/api@$PIN"
`
	if err := os.WriteFile(dir+"/cosign", []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIN", baseDigest)
	if verify(t.Context(), s, baseDigest) == nil {
		t.Fatal("accepted stale tag")
	}
	if verify(t.Context(), s, newDigest) == nil {
		t.Fatal("ignored verifier failure")
	}
	t.Setenv("PIN", newDigest)
	if err := verify(t.Context(), s, newDigest); err != nil {
		t.Fatal(err)
	}
}
