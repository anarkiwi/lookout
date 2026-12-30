package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	baseDigest = "sha256:" + strings.Repeat("a", 64)
	newDigest  = "sha256:" + strings.Repeat("b", 64)
	testSvc    = Service{Name: "web", Project: "demo", File: "/etc/demo/compose.yml", Image: "docker.io/library/nginx:stable", Mode: "approved", Approved: newDigest, Timeout: 120}
)

type fakeEngine struct {
	running           string
	calls             []string
	failure, rollback error
}

func (f *fakeEngine) Current(context.Context, Service, string) (string, error) { return f.running, nil }
func (f *fakeEngine) Deploy(_ context.Context, _ Service, d string) error {
	f.calls = append(f.calls, d)
	if d == newDigest && f.failure != nil {
		return f.failure
	}
	if d == baseDigest && f.rollback != nil {
		return f.rollback
	}
	f.running = d
	return nil
}
func TestDecisions(t *testing.T) {
	ctx := t.Context()
	f := &fakeEngine{running: baseDigest}
	e := engine{f, journal{}, func(journal) error { return nil }, func(context.Context, Service, string) error { return errors.New("unsigned") }, 100}
	s := testSvc
	check := func(want string, apply, fail bool) {
		t.Helper()
		got, err := e.process(ctx, s, newDigest, apply)
		if want != got || fail != (err != nil) {
			t.Fatalf("%s got %s %v", want, got, err)
		}
	}
	s.Mode = "monitor"
	check("available", true, false)
	s.Mode = "approved"
	s.Approved = baseDigest
	check("awaiting_approval", true, false)
	s.Approved = newDigest
	s.Cooldown = 60
	check("cooldown", true, false)
	e.now += 60
	check("eligible", false, false)
	s.Mode = "signed"
	s.Cooldown = 0
	check("rejected", true, true)
	if len(f.calls) != 0 {
		t.Fatal("unexpected mutations")
	}
	s.Mode = "approved"
	f.failure = errPreflight
	check("preflight_failed", true, true)
	if len(f.calls) != 1 {
		t.Fatal("rolled back before mutation")
	}
	f.failure = errors.New("unhealthy")
	check("rolled_back", true, true)
	check("quarantined", true, false)
	if len(f.calls) != 3 || f.calls[2] != baseDigest {
		t.Fatal(f.calls)
	}
	e.state = journal{}
	f.rollback = errors.New("broken")
	check("rollback_failed", true, true)
	check("pending", true, true)
	s.File = "/wrong"
	if e.restore(ctx, s) == nil {
		t.Fatal("policy drift")
	}
	s.File = testSvc.File
	f.rollback = nil
	if err := e.restore(ctx, s); err != nil {
		t.Fatal(err)
	}
	e.state = journal{}
	f.failure = nil
	check("updated", true, false)
	check("current", true, false)
}
func encoded(v any) string { b, _ := json.Marshal(v); return string(b) }
func TestCLI(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(file, []byte(encoded([]Service{testSvc})), 0600); err != nil {
		t.Fatal(err)
	}
	batch := encoded([]Candidate{{"web", newDigest}})
	f := &fakeEngine{running: baseDigest}
	var out strings.Builder
	call := func(input string, fail bool, args ...string) {
		t.Helper()
		out.Reset()
		err := run(t.Context(), args, strings.NewReader(input), &out, f)
		if fail != (err != nil) {
			t.Fatalf("%v: %v", args, err)
		}
	}
	call("", true)
	call("", false, "targets", file)
	if strings.Contains(out.String(), "approved") || !strings.Contains(out.String(), testSvc.Image) {
		t.Fatal(out.String())
	}
	call("[]", false, "monitor")
	for _, input := range []string{"[]", batch + "{}", strings.Repeat(" ", 1<<20) + "[]", strings.Replace(batch, "web", "other", 1), strings.Replace(batch, newDigest, "latest", 1), strings.Replace(batch, "web\"", "web\",\"file\":\"/tmp/fake\"", 1), encoded([]Candidate{{"web", newDigest}, {"web", baseDigest}})} {
		call(input, true, "apply", file, dir)
	}
	call(batch, false, "plan", file, dir)
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
	f.failure = errors.New("failed")
	f.rollback = f.failure
	call(batch, true, "apply", file, dir)
	call(batch, true, "apply", file, dir)
	f.rollback = nil
	call("", false, "recover", file, dir)
	call(batch, false, "apply", file, dir)
	if !strings.Contains(out.String(), "quarantined") {
		t.Fatal(out.String())
	}
	metrics, err := os.ReadFile(filepath.Join(dir, "lookout.prom"))
	if err != nil || !strings.Contains(string(metrics), "quarantined") {
		t.Fatal(err)
	}
}
func TestPolicy(t *testing.T) {
	for _, change := range []func(*Service){
		func(s *Service) { s.Name = "-x" }, func(s *Service) { s.File = "relative" }, func(s *Service) { s.Timeout = -1 }, func(s *Service) { s.Approved = "bad" }, func(s *Service) { s.Mode = "force" }, func(s *Service) { s.Mode = "signed" }, func(s *Service) { s.Mode = "monitor" }, func(s *Service) { s.Image = "nginx" }, func(s *Service) { s.Probe = "sh" },
	} {
		s := testSvc
		change(&s)
		if _, err := policy(strings.NewReader(encoded([]Service{s}))); err == nil {
			t.Fatal(s)
		}
	}
	s := testSvc
	s.Mode = ""
	s.Approved = ""
	s.Timeout = 0
	p, err := policy(strings.NewReader(encoded([]Service{s})))
	if err != nil || p[0].Mode != "monitor" || p[0].Timeout != 120 {
		t.Fatal(p, err)
	}
	if err := run(t.Context(), []string{"targets", "/missing"}, nil, io.Discard, nil); err == nil {
		t.Fatal("missing policy")
	}
}
