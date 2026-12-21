package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
)

// VBM-046: the personal bridge waited four days on a QR channel that had no
// producer left (the socket closed as an "expected" disconnect, so whatsmeow
// sent no event and never closed the channel). The pairing loop must never
// wait forever: each attempt is bounded, logs a line, and ends on a closed
// socket so the next attempt opens a fresh one.

// fakeQRSocket stands in for *whatsmeow.Client. Each GetQRChannel call takes
// the next scripted channel; with none left it hands out one that never
// yields, which is the four-day hang.
//
// Like whatsmeow, each GetQRChannel registers a QR listener that a Disconnect
// does not remove. A listener left from an earlier attempt has a cancelled
// context, and on the next socket's first QR event it closes that socket. The
// fake models that as a Connect that fails while a stale listener is there.
type fakeQRSocket struct {
	mu          sync.Mutex
	listeners   int
	channels    []chan whatsmeow.QRChannelItem
	getErr      error
	connErr     error
	connected   bool
	connects    int
	disconnects int
}

func (f *fakeQRSocket) GetQRChannel(_ context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	f.listeners++
	if len(f.channels) == 0 {
		return make(chan whatsmeow.QRChannelItem), nil
	}
	ch := f.channels[0]
	f.channels = f.channels[1:]
	return ch, nil
}

func (f *fakeQRSocket) dropQRListeners() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listeners = 0
}

func (f *fakeQRSocket) Connect() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connects++
	if f.connErr != nil {
		return f.connErr
	}
	if f.listeners > 1 {
		return errors.New("a stale QR listener closed the socket")
	}
	f.connected = true
	return nil
}

func (f *fakeQRSocket) Disconnect() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disconnects++
	f.connected = false
}

func (f *fakeQRSocket) IsConnected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeQRSocket) counts() (connects, disconnects int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connects, f.disconnects
}

// logLines collects the loop's log lines.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logLines) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func newTestLoop(sock qrSocket, logs *logLines) *pairingLoop {
	return newPairingLoop(sock, pairingLoopConfig{
		bound:    150 * time.Millisecond,
		pause:    10 * time.Millisecond,
		freshFor: time.Second,
		logf:     logs.logf,
		onCode:   func(string) {},
		onEnd:    func() {},
	})
}

func TestPairingAttemptWithASilentChannelEndsAtItsBound(t *testing.T) {
	sock := &fakeQRSocket{}
	logs := &logLines{}
	loop := newTestLoop(sock, logs)

	done := make(chan string, 1)
	go func() { done <- loop.attempt(context.Background(), 1) }()

	select {
	case outcome := <-done:
		if outcome != "bounded" {
			t.Fatalf("outcome = %q, want bounded", outcome)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("attempt still waiting on a channel that never yields: the four-day hang")
	}
	if _, d := sock.counts(); d < 1 {
		t.Fatalf("disconnects = %d, want the dead socket closed for a fresh one", d)
	}
	if sock.IsConnected() {
		t.Fatal("socket still marked connected after the attempt ended")
	}
}

func scripted(items ...whatsmeow.QRChannelItem) chan whatsmeow.QRChannelItem {
	ch := make(chan whatsmeow.QRChannelItem, len(items))
	for _, it := range items {
		ch <- it
	}
	return ch
}

func TestPairingLoopOpensAFreshSocketAfterAnyEndAndLogsEachAttempt(t *testing.T) {
	sock := &fakeQRSocket{channels: []chan whatsmeow.QRChannelItem{
		make(chan whatsmeow.QRChannelItem), // silent: the hang
		scripted(whatsmeow.QRChannelTimeout),
		scripted(whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "2@c"}, whatsmeow.QRChannelSuccess),
	}}
	logs := &logLines{}
	loop := newTestLoop(sock, logs)

	done := make(chan bool, 1)
	go func() { done <- loop.run(context.Background(), 0) }()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("run = false, want paired on the third socket")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run still waiting")
	}
	if c, d := sock.counts(); c != 3 || d != 2 {
		t.Fatalf("connects, disconnects = %d, %d; want 3 sockets, the two dead ones closed", c, d)
	}
	got := logs.all()
	for _, want := range []string{
		"Connection attempt 1...", "Pairing attempt 1 ended: bounded",
		"Connection attempt 2...", "Pairing attempt 2 ended: timeout",
		"Connection attempt 3...", "Pairing attempt 3 ended: success",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("log lacks %q:\n%s", want, got)
		}
	}
}

func TestPairingLoopWithALimitGivesUp(t *testing.T) {
	sock := &fakeQRSocket{connErr: errors.New("dial failed")}
	loop := newTestLoop(sock, &logLines{})
	if loop.run(context.Background(), 3) {
		t.Fatal("run = true with every connect failing")
	}
	if c, _ := sock.counts(); c != 3 {
		t.Fatalf("connects = %d, want 3", c)
	}
}

func TestPairingLoopStopsWhenItsContextEnds(t *testing.T) {
	loop := newTestLoop(&fakeQRSocket{}, &logLines{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- loop.run(ctx, 0) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("run = true after a stop")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run ignored its context")
	}
}

// ensureFresh is the gate before PairPhone: a phone code lives only as long
// as the login socket it was asked on, and whatsmeow closes that socket when
// its QR codes run out (about 160 s). So the code is asked on a live socket
// that is still young.

func codeThenOpen() chan whatsmeow.QRChannelItem {
	return scripted(whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "2@c"})
}

func waitLive(t *testing.T, loop *pairingLoop) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if loop.isLive() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no socket went live")
}

func TestEnsureFreshPassesOnAYoungLiveSocket(t *testing.T) {
	sock := &fakeQRSocket{channels: []chan whatsmeow.QRChannelItem{codeThenOpen()}}
	loop := newPairingLoop(sock, pairingLoopConfig{bound: time.Minute, pause: time.Minute, freshFor: time.Minute,
		logf: (&logLines{}).logf, onCode: func(string) {}, onEnd: func() {}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.run(ctx, 0)
	waitLive(t, loop)

	wctx, wcancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer wcancel()
	if err := loop.ensureFresh(wctx); err != nil {
		t.Fatalf("ensureFresh = %v, want nil on a young live socket", err)
	}
	if c, _ := sock.counts(); c != 1 {
		t.Fatalf("connects = %d, want the same socket kept", c)
	}
}

func TestEnsureFreshFailsClearlyWhenNoSocketComes(t *testing.T) {
	sock := &fakeQRSocket{connErr: errors.New("dial failed")}
	loop := newTestLoop(sock, &logLines{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.run(ctx, 0)

	wctx, wcancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer wcancel()
	err := loop.ensureFresh(wctx)
	if !errors.Is(err, errSocketNotLive) {
		t.Fatalf("ensureFresh = %v, want errSocketNotLive", err)
	}
}

func TestEnsureFreshWakesALoopInItsPause(t *testing.T) {
	sock := &fakeQRSocket{channels: []chan whatsmeow.QRChannelItem{
		scripted(whatsmeow.QRChannelTimeout), // first socket dies at once
		codeThenOpen(),
	}}
	loop := newPairingLoop(sock, pairingLoopConfig{bound: time.Minute, pause: time.Hour, freshFor: time.Minute,
		logf: (&logLines{}).logf, onCode: func(string) {}, onEnd: func() {}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.run(ctx, 0)
	time.Sleep(50 * time.Millisecond) // the loop is now in its one-hour pause

	wctx, wcancel := context.WithTimeout(context.Background(), time.Second)
	defer wcancel()
	if err := loop.ensureFresh(wctx); err != nil {
		t.Fatalf("ensureFresh = %v, want the loop woken and a live socket", err)
	}
	if c, _ := sock.counts(); c != 2 {
		t.Fatalf("connects = %d, want a second socket", c)
	}
}

func TestEnsureFreshRecyclesAStaleSocket(t *testing.T) {
	sock := &fakeQRSocket{channels: []chan whatsmeow.QRChannelItem{codeThenOpen(), codeThenOpen()}}
	loop := newPairingLoop(sock, pairingLoopConfig{bound: time.Minute, pause: time.Hour, freshFor: 20 * time.Millisecond,
		logf: (&logLines{}).logf, onCode: func(string) {}, onEnd: func() {}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.run(ctx, 0)
	waitLive(t, loop)
	time.Sleep(50 * time.Millisecond) // the first socket is now stale

	wctx, wcancel := context.WithTimeout(context.Background(), time.Second)
	defer wcancel()
	if err := loop.ensureFresh(wctx); err != nil {
		t.Fatalf("ensureFresh = %v, want a fresh socket", err)
	}
	if c, d := sock.counts(); c != 2 || d != 1 {
		t.Fatalf("connects, disconnects = %d, %d; want the stale socket closed and a new one", c, d)
	}
}

// A recycle asked of a socket that then ended on its own must not end the
// next socket before its first code.
func TestPairingAttemptIgnoresARecycleBeforeItsFirstCode(t *testing.T) {
	ch := make(chan whatsmeow.QRChannelItem)
	sock := &fakeQRSocket{channels: []chan whatsmeow.QRChannelItem{ch}}
	loop := newTestLoop(sock, &logLines{})
	go func() {
		time.Sleep(20 * time.Millisecond)
		signal1(loop.recycle) // late, from an earlier socket
		time.Sleep(20 * time.Millisecond)
		ch <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "2@c"}
	}()
	if got := loop.attempt(context.Background(), 1); got != "bounded" {
		t.Fatalf("outcome = %q, want bounded: the late recycle ended a socket before its first code", got)
	}
}
