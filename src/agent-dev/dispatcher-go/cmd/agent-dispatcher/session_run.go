package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func run(dir string, wait time.Duration) error {
	return runWithHandshake(dir, wait, nil)
}

func runWithHandshake(dir string, wait time.Duration, handshake *startupHandshake) error {
	return runWithContainerLock(dir, wait, handshake, lockDispatcher)
}

// Production entry points always use lockDispatcher. Tests use a private
// lock directory through this internal seam, without weakening exclusion.
func runWithContainerLock(dir string, wait time.Duration, handshake *startupHandshake, acquireLock func() (*os.File, error)) (runErr error) {
	containerLock, err := acquireLock()
	if err != nil {
		return err
	}
	defer containerLock.Close()
	lock, err := lockState(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	p, j, err := loadState(dir)
	if err != nil {
		return err
	}
	if !allowed(dir, p) {
		return errStopped
	}
	// Keep signal handling active until terminal lifecycle metadata is saved.
	// The launcher may signal the child while aborting failed readiness.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithDeadline(ctx, p.Expires)
	defer cancel()
	stats := &transportStats{}
	finalStatus := "NOT_ATTEMPTED"
	if handshake != nil {
		if err := checkDetachedSession(dir, p, j, wait); err != nil {
			return err
		}
		handshake.startedAt = time.Now().UTC()
		lifecycle := daemonLifecycle{PolicySHA: j.PolicySHA, Phase: "STARTING", StartedAt: handshake.startedAt}
		if err := saveLifecycle(dir, lifecycle); err != nil {
			return err
		}
		// A failed preflight must save its terminal phase before closing
		// readiness: EOF can cause the launcher to signal this process.
		defer handshake.close()
		defer func() {
			lifecycle.Phase = "EXITED"
			if runErr != nil {
				lifecycle.Phase = "HALTED"
			}
			lifecycle.EndedAt = time.Now().UTC()
			lifecycle.Transport = stats.snapshot()
			lifecycle.FinalStatus = finalStatus
			lifecycle.DispatcherResources = dispatcherResources()
			if err := saveLifecycle(dir, lifecycle); err != nil && runErr == nil {
				runErr = err
			}
		}()
	}
	if taskLimitReached(p, j) {
		fmt.Println("TASK_LIMIT_REACHED")
		return nil
	}
	if handshake != nil {
		// EOF on the launcher acknowledgement pipe cancels owned preflight
		// commands even if readiness has not yet been sent.
		handshake.watch(ctx, cancel)
	}
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !allowed(dir, p) {
					cancel()
					return
				}
			}
		}
	}()
	if err = scannerPreflight(ctx, p); err != nil {
		return err
	}
	api := github{p: p, stats: stats}
	if err = api.verify(ctx); err != nil {
		return err
	}
	obs, err := openLiveObserver(ctx, dir, p, j, api)
	if err != nil {
		return err
	}
	if obs != nil {
		stopHeartbeat := obs.heartbeat(ctx)
		defer func() {
			stopHeartbeat()
			if err := obs.finish(j, runErr, taskLimitReached(p, j)); err != nil {
				finalStatus = "FAILED"
				if runErr == nil {
					runErr = err
				}
			} else {
				finalStatus = "CONFIRMED"
			}
		}()
	}
	if !p.LiveStatus {
		finalStatus = "DISABLED"
	}
	if handshake != nil {
		// Live status initialization is part of readiness, not work admission.
		if err := handshake.confirm(ctx); err != nil {
			return err
		}
		if !allowed(dir, p) || ctx.Err() != nil {
			return errStopped
		}
		if err := saveLifecycle(dir, daemonLifecycle{PolicySHA: j.PolicySHA, Phase: "ACTIVE", StartedAt: handshake.startedAt}); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(wait)
	idle, failures := 0, 0
	for {
		if err := obs.healthy(); err != nil {
			return err
		}
		worked, err := runObservedCycle(ctx, dir, p, j, api, execute, obs)
		if errors.Is(err, errPollUnavailable) && wait > 0 && ctx.Err() == nil && time.Now().Before(deadline) {
			failures++
			if failures >= 3 {
				return err
			}
			if err := pausePoll(ctx, deadline, pollDelay(failures-1, rand.IntN(6))); err != nil {
				return err
			}
			if !time.Now().Before(deadline) {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		failures = 0
		if taskLimitReached(p, j) {
			fmt.Println("TASK_LIMIT_REACHED")
			return nil
		}
		if wait == 0 || !time.Now().Before(deadline) {
			if !worked {
				fmt.Println("NO_APPROVED_TASK")
			}
			return nil
		}
		if worked {
			idle = 0
			continue
		}
		if err := pausePoll(ctx, deadline, pollDelay(idle, rand.IntN(6))); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		idle = min(idle+1, 2)
	}
}

func pollDelay(idle, jitter int) time.Duration {
	seconds := 30 << min(max(idle, 0), 2)
	return time.Duration(min(seconds+min(max(jitter, 0), 5), 120)) * time.Second
}

func pausePoll(ctx context.Context, deadline time.Time, delay time.Duration) error {
	timer := time.NewTimer(min(delay, max(time.Until(deadline), 0)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return errStopped
	case <-timer.C:
		return nil
	}
}
