// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

func TestReconnectBackoffResetsAfterHealthySession(t *testing.T) {
	b := newReconnectBackoff(100*time.Millisecond, 3*time.Second)
	b.jitter = nil // exact values

	failed := errors.New("controller offline")
	var waits []time.Duration
	// An outage: every attempt fails, so the delay doubles up to the cap.
	for i := 0; i < 7; i++ {
		waits = append(waits, b.next(false, failed, 0))
	}
	want := []time.Duration{100, 200, 400, 800, 1600, 3000, 3000}
	for i, w := range want {
		if waits[i] != w*time.Millisecond {
			t.Fatalf("outage wait %d = %s, want %s (all: %v)", i, waits[i], w*time.Millisecond, waits)
		}
	}
	// The controller came back; that session ran and ended cleanly (e.g. the
	// controller restarted). The next reconnect must use the minimum delay,
	// not the 3s left over from the outage — the off-by-one this fixes.
	if got := b.next(true, nil, time.Hour); got != 100*time.Millisecond {
		t.Fatalf("wait after a healthy session = %s, want the minimum 100ms", got)
	}
	// And failures start doubling from the minimum again, exactly as at start.
	if got := b.next(false, failed, 0); got != 100*time.Millisecond {
		t.Fatalf("first failure after recovery waited %s, want 100ms", got)
	}
	if got := b.next(false, failed, 0); got != 200*time.Millisecond {
		t.Fatalf("second failure after recovery waited %s, want 200ms", got)
	}
	// A session that authenticated but then failed keeps backing off.
	if got := b.next(true, failed, time.Hour); got != 400*time.Millisecond {
		t.Fatalf("authenticated-then-failed wait = %s, want continued backoff 400ms", got)
	}
}

func TestReconnectJitterStaysWithinTwentyPercent(t *testing.T) {
	const base = time.Second
	seenLow, seenHigh := false, false
	for i := 0; i < 2000; i++ {
		got := reconnectJitter(base)
		if got < 800*time.Millisecond || got > 1200*time.Millisecond {
			t.Fatalf("jittered %s to %s, outside ±20%%", base, got)
		}
		seenLow = seenLow || got < 950*time.Millisecond
		seenHigh = seenHigh || got > 1050*time.Millisecond
	}
	if !seenLow || !seenHigh {
		t.Fatal("jitter does not spread delays across the range")
	}
	if reconnectJitter(0) != 0 {
		t.Fatal("a zero delay must stay zero")
	}
}

// FND-0198: a controller that keeps ending sessions right after accepting them
// is approached ever more slowly, while a single short session, or a long one
// in between, starts over from the minimum.
func TestReconnectBackoffGrowsOverShortSessions(t *testing.T) {
	b := newReconnectBackoff(100*time.Millisecond, time.Second)
	b.jitter = nil
	for i, step := range []struct {
		err    error
		lasted time.Duration
		want   time.Duration
	}{
		{errors.New("controller offline"), 0, 100}, {errors.New("controller offline"), 0, 200}, {errors.New("controller offline"), 0, 400},
		{nil, time.Second, 100}, {nil, time.Second, 200}, {nil, shortSession - 1, 400}, {nil, 0, 800}, {nil, 0, 1000}, {nil, 0, 1000},
		{nil, shortSession, 100}, {nil, time.Second, 100}, {nil, time.Second, 200},
	} {
		if got := b.next(step.err == nil, step.err, step.lasted); got != step.want*time.Millisecond {
			t.Fatalf("step %d: wait = %s, want %dms", i, got, step.want)
		}
	}
}

// TestRunReverseReconnectsPromptlyAfterControllerRestart drives RunReverse
// through an outage (backoff grows to the maximum), then a session that the
// controller ends, and checks that the following wait is the minimum delay
// rather than the leftover maximum. The waits are recorded, not slept.
func TestRunReverseReconnectsPromptlyAfterControllerRestart(t *testing.T) {
	hostKey := newTestHostSigner(t)
	const minDelay, maxDelay = 20 * time.Millisecond, 600 * time.Millisecond
	var delays []time.Duration
	attempts := 0
	err := RunReverse(context.Background(), ReverseOptions{
		ControllerAddress:     "127.0.0.1:9443",
		ControllerFingerprint: ssh.FingerprintSHA256(hostKey.PublicKey()),
		ServerName:            "rev",
		KnownHostsPath:        filepath.Join(t.TempDir(), "known_hosts"),
		MinRetryDelay:         minDelay,
		MaxRetryDelay:         maxDelay,
		Log:                   io.Discard,
		wait: func(_ context.Context, delay time.Duration) error {
			delays = append(delays, delay)
			if len(delays) == 7 {
				return errStopReverse
			}
			return nil
		},
		NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
			// Attempts 1-6 fail (the backoff reaches its maximum), 7 gets a
			// controller that accepts and then goes away.
			if attempts++; attempts < 7 {
				return nil, errors.New("controller offline")
			}
			clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:41000", "127.0.0.1:9443")
			go serveFakeController(serverConn, hostKey)
			return clientConn, nil
		},
	}, Server{Mode: transport.ModeReverse, HostKeyPath: filepath.Join(t.TempDir(), "agent_key")})
	if !errors.Is(err, errStopReverse) || len(delays) != 7 {
		t.Fatalf("RunReverse error = %v after waits %v", err, delays)
	}
	if delays[5] < maxDelay*8/10 {
		t.Fatalf("the outage did not reach the maximum delay: %v", delays)
	}
	if delays[6] > minDelay*12/10 {
		t.Fatalf("waited %s after the session, want about the minimum %s", delays[6], minDelay)
	}
}

// errStopReverse is returned by a test's wait to end RunReverse.
var errStopReverse = errors.New("stopped by the test")

type countingCollector struct{ n atomic.Int32 }

func (c *countingCollector) Collect(context.Context) (proto.MetricsSnapshot, error) {
	n := c.n.Add(1)
	return proto.MetricsSnapshot{Timestamp: time.Now().UTC(), ProcessCount: uint64(n)}, nil
}

type countingQueue struct {
	noopMetricsQueue
	n   atomic.Int32
	err atomic.Bool // Enqueue fails
}

var errQueueBroken = errors.New("the queue is broken")

func (q *countingQueue) Enqueue(proto.MetricsSnapshot) error {
	if q.err.Load() {
		return errQueueBroken
	}
	q.n.Add(1)
	return nil
}

// TestOfflineMetricsFollowTheConfiguredInterval: with reconnect attempts much
// more frequent than the offline-metrics interval, snapshots must still be
// queued at the configured rate, not once per attempt.
func TestOfflineMetricsFollowTheConfiguredInterval(t *testing.T) {
	const interval = 100 * time.Millisecond
	queue := &countingQueue{}
	attempts := 0
	started := time.Now()
	err := RunReverse(context.Background(), ReverseOptions{
		ControllerAddress:      "127.0.0.1:9443",
		ControllerFingerprint:  "SHA256:unused",
		ServerName:             "rev",
		KnownHostsPath:         filepath.Join(t.TempDir(), "known_hosts"),
		OfflineMetricsInterval: interval,
		Log:                    io.Discard,
		wait: func(context.Context, time.Duration) error {
			if attempts >= 20 && queue.n.Load() >= 3 {
				return errStopReverse
			}
			if time.Since(started) > 30*time.Second {
				return errors.New("too few snapshots were queued")
			}
			time.Sleep(5 * time.Millisecond)
			return nil
		},
		NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
			attempts++
			return nil, errors.New("controller offline")
		},
	}, Server{Mode: transport.ModeReverse, HostKeyPath: filepath.Join(t.TempDir(), "agent_key"),
		MetricsCollector: &countingCollector{}, MetricsQueue: queue})
	elapsed := time.Since(started)
	if !errors.Is(err, errStopReverse) {
		t.Fatalf("RunReverse error = %v (%d attempts, %d snapshots)", err, attempts, queue.n.Load())
	}
	// A slow machine only makes the ticker skip ticks, never add any.
	if queued := time.Duration(queue.n.Load()); queued > elapsed/interval {
		t.Fatalf("queued %d snapshots in %s at a %s interval, over %d attempts", queued, elapsed, interval, attempts)
	}
}

// While a session is up nothing is queued: the controller collects live. A
// failure to queue is reported (FND-0200).
func TestOfflineMetricsPauseWhileConnected(t *testing.T) {
	queue := &countingQueue{}
	var connected atomic.Bool
	connected.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	ticks := make(chan time.Time)
	reported := make(chan error, 10)
	done := make(chan struct{})
	go func() {
		defer close(done)
		queueOfflineMetrics(ctx, ticks, &countingCollector{}, queue, &connected, func(err error) { reported <- err })
	}()
	defer func() {
		cancel()
		<-done
	}()
	// A tick is taken only once the one before it has been dealt with.
	tick := func() { ticks <- time.Time{}; ticks <- time.Time{} }

	tick()
	connected.Store(true)
	if n := queue.n.Load(); n != 0 {
		t.Fatalf("queued %d snapshots while connected", n)
	}
	connected.Store(false)
	tick()
	if queue.n.Load() == 0 {
		t.Fatal("nothing queued after the session ended")
	}
	if len(reported) != 0 {
		t.Fatalf("a failure was reported: %v", <-reported)
	}
	queue.err.Store(true)
	tick()
	if err := <-reported; !errors.Is(err, errQueueBroken) {
		t.Fatalf("reported %v, want the queue's error", err)
	}
}

func TestOfflineMetricsFailuresAreLoggedOncePerKind(t *testing.T) {
	var out bytes.Buffer
	report := offlineMetricsFailureLog(&out)
	report(errQueueBroken)
	report(errQueueBroken)
	report(errors.New("collect metrics: no permission"))
	lines := logLines(out.String())
	if len(lines) != 2 || !strings.Contains(lines[0], errQueueBroken.Error()) || !strings.Contains(lines[1], "no permission") {
		t.Fatalf("log = %q, want one line for each kind of failure", out.String())
	}
}
