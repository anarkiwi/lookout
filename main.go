package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func atomicWrite(dir *os.File, name string, b []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(dir.Name(), ".lookout-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir.Name(), name)); err != nil {
		return err
	}
	return dir.Sync()
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer, a adapter) error {
	if len(args) == 1 && args[0] == "monitor" {
		return monitor(ctx, in, out)
	}
	if !(len(args) == 2 && args[0] == "targets" || len(args) == 3 && (args[0] == "plan" || args[0] == "apply" || args[0] == "recover")) {
		return errors.New("usage: lookout monitor | targets POLICY | {plan|apply|recover} POLICY STATE_DIR")
	}
	f, err := os.Open(args[1])
	if err != nil {
		return err
	}
	defer f.Close()
	services, err := policy(f)
	if err != nil {
		return err
	}
	if args[0] == "targets" {
		targets := make([]map[string]string, len(services))
		for i, s := range services {
			targets[i] = map[string]string{"name": s.Name, "image": s.Image}
		}
		return json.NewEncoder(out).Encode(targets)
	}
	dir, err := os.Open(args[2])
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("state directory must be owned by caller and not writable by others")
	}
	if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock state directory: %w", err)
	}
	state := journal{}
	jf, err := os.Open(filepath.Join(dir.Name(), "state.json"))
	if err == nil {
		defer jf.Close()
		if err = decode(jf, &state); err != nil || state == nil {
			return errors.New("invalid journal")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	save := func(j journal) error {
		b, err := json.Marshal(j)
		if err != nil {
			return err
		}
		if len(b) > 1<<20 {
			return errors.New("journal exceeds 1 MiB")
		}
		return atomicWrite(dir, "state.json", b, 0600)
	}
	e := engine{a, state, save, verify, time.Now().Unix()}
	for name, r := range state {
		if r.Previous == "" {
			continue
		}
		if args[0] != "recover" || r.Service.Name != name {
			return fmt.Errorf("pending recovery for %s", name)
		}
		found := false
		for _, s := range services {
			if s.Name == name {
				found = true
				fmt.Fprintf(out, "recovering %s\n", name)
				if err := e.restore(ctx, s); err != nil {
					return err
				}
			}
		}
		if !found {
			return fmt.Errorf("missing original policy for %s", name)
		}
	}
	if args[0] == "recover" {
		return nil
	}
	batch, err := candidates(in, services)
	if err != nil {
		return err
	}
	start := time.Now()
	metrics := ""
	for i, s := range services {
		d := batch[s.Name]
		fmt.Fprintf(out, "[%d/%d +%s] %s %s ", i+1, len(services), time.Since(start).Round(time.Second), s.Name, d)
		status, err := e.process(ctx, s, d, args[0] == "apply")
		fmt.Fprintln(out, status)
		metrics += fmt.Sprintf("lookout_service_status{service=%q,status=%q} 1\n", s.Name, status)
		if err != nil {
			if args[0] == "apply" {
				err = errors.Join(err, atomicWrite(dir, "lookout.prom", []byte(metrics+"lookout_run_success 0\n"), 0644))
			}
			return fmt.Errorf("%s: %w", s.Name, err)
		}
	}
	if args[0] == "plan" {
		return nil
	}
	metrics += fmt.Sprintf("lookout_run_success 1\nlookout_last_success_timestamp_seconds %d\n", time.Now().Unix())
	return atomicWrite(dir, "lookout.prom", []byte(metrics), 0644)
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, compose{}); err != nil {
		fmt.Fprintln(os.Stderr, "lookout:", err)
		os.Exit(1)
	}
}
