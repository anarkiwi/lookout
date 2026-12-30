package main

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var errPreflight = errors.New("preflight failed")

type adapter interface {
	Current(context.Context, Service, string) (string, error)
	Deploy(context.Context, Service, string) error
}
type record struct {
	Service                      Service
	Candidate, Previous, Blocked string
	Since                        int64
}
type journal map[string]record
type engine struct {
	adapter
	state journal
	save  func(journal) error
	check func(context.Context, Service, string) error
	now   int64
}

func (e engine) restore(ctx context.Context, s Service) error {
	r := e.state[s.Name]
	if r.Previous == "" {
		return nil
	}
	if r.Service != s || !digestPattern.MatchString(r.Previous) {
		return errors.New("pending recovery requires original policy and valid prior digest")
	}
	if err := e.Deploy(ctx, s, r.Previous); err != nil {
		return fmt.Errorf("rollback failed: %w", err)
	}
	r.Blocked = r.Candidate
	r.Previous = ""
	e.state[s.Name] = r
	return e.save(e.state)
}

func (e engine) process(ctx context.Context, s Service, d string, apply bool) (string, error) {
	r := e.state[s.Name]
	if r.Previous != "" {
		return "pending", errors.New("run recover first")
	}
	old, err := e.Current(ctx, s, d)
	if err != nil {
		return "inspection_failed", err
	}
	if !digestPattern.MatchString(old) {
		return "inspection_failed", errors.New("unusable running digest")
	}
	if old == d {
		if apply && r.Candidate != d {
			e.state[s.Name] = record{Service: s, Candidate: d, Since: e.now, Blocked: r.Blocked}
			return "current", e.save(e.state)
		}
		return "current", nil
	}
	if s.Mode == "monitor" {
		return "available", nil
	}
	if s.Mode == "approved" && s.Approved != d {
		return "awaiting_approval", nil
	}
	if r.Blocked == d {
		return "quarantined", nil
	}
	if r.Candidate != d || r.Service != s {
		if apply && s.Mode == "signed" && s.Cooldown > 0 {
			if err := e.check(ctx, s, d); err != nil {
				return "rejected", err
			}
		}
		r = record{Service: s, Candidate: d, Since: e.now, Blocked: r.Blocked}
		if apply {
			e.state[s.Name] = r
			if err := e.save(e.state); err != nil {
				return "journal_failed", err
			}
		}
	}
	if e.now-r.Since < int64(s.Cooldown) {
		return "cooldown", nil
	}
	if !apply {
		return "eligible", nil
	}
	if s.Mode == "signed" {
		if err := e.check(ctx, s, d); err != nil {
			return "rejected", err
		}
	}
	r.Previous = old
	e.state[s.Name] = r
	if err := e.save(e.state); err != nil {
		return "journal_failed", err
	}
	if err := e.Deploy(ctx, s, d); err != nil {
		if errors.Is(err, errPreflight) {
			r.Previous = ""
			e.state[s.Name] = r
			return "preflight_failed", errors.Join(err, e.save(e.state))
		}
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(s.Timeout+300)*time.Second)
		defer cancel()
		if failure := e.restore(rollback, s); failure != nil {
			return "rollback_failed", errors.Join(err, failure)
		}
		return "rolled_back", err
	}
	r.Previous = ""
	e.state[s.Name] = r
	return "updated", e.save(e.state)
}
