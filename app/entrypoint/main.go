//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

const plexBinary = "/usr/lib/plexmediaserver/Plex Media Server"

// defaultUnameEnv populates key from a NUL-terminated utsname field if unset.
// Linux utsname char arrays are int8 on amd64 and uint8 on arm64.
func defaultUnameEnv[T ~int8 | ~uint8](key string, field []T) {
	if os.Getenv(key) != "" {
		return
	}
	var value []byte
	for _, c := range field {
		if c == 0 {
			break
		}
		value = append(value, byte(c))
	}
	_ = os.Setenv(key, string(value))
}

func waitForPlex(mainPID int) int {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to wait for Plex: %v\n", err)
			return 1
		}
		if pid == mainPID {
			if status.Signaled() {
				return 128 + int(status.Signal())
			}
			if status.Exited() {
				return status.ExitStatus()
			}
		}
	}
}

// runConfigure runs startup configuration and cancels it on SIGINT or SIGTERM.
func runConfigure(sigCh <-chan os.Signal) (os.Signal, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- configurePlex(ctx) }()

	select {
	case sig := <-sigCh:
		cancel()
		return sig, nil
	case err := <-done:
		return nil, err
	}
}

func main() {
	// HUP has no recipient until Plex starts. Queue termination signals across startup.
	signal.Ignore(syscall.SIGHUP)
	sigCh := make(chan os.Signal, 16)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	var u syscall.Utsname
	if syscall.Uname(&u) == nil {
		defaultUnameEnv("PLEX_MEDIA_SERVER_INFO_MODEL", u.Machine[:])
		defaultUnameEnv("PLEX_MEDIA_SERVER_INFO_PLATFORM_VERSION", u.Release[:])
	}

	stop, err := runConfigure(sigCh)
	if sig, ok := stop.(syscall.Signal); ok {
		os.Exit(128 + int(sig))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "entrypoint configuration error: %v\n", err)
		os.Exit(1)
	}

	signal.Notify(sigCh, syscall.SIGHUP)
	cmd := exec.Command(plexBinary, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to start Plex Media Server: %v\n", err)
		os.Exit(1)
	}

	go func() {
		for sig := range sigCh {
			_ = cmd.Process.Signal(sig)
		}
	}()
	os.Exit(waitForPlex(cmd.Process.Pid))
}
