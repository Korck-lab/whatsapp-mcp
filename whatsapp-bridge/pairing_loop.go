package main

// VBM-046: the pairing loop never waits forever.
//
// whatsmeow's QR channel ends with an event ("success", "timeout", an error)
// only when one reaches it. A socket that closes as an "expected" disconnect
// (Disconnect called before the first QR event) sends none, so the channel
// stays open with no producer, and its context is watched only by the QR
// emitter, which never started. The personal bridge waited on such a channel
// for four days with no socket to WhatsApp.
//
// So each attempt here is bounded on its own clock, logs one line when it
// starts and one when it ends, and closes its socket on any end but success,
// so the next attempt opens a fresh one. It also drops its QR listener: a
// Disconnect does not remove it, and a listener left from an ended attempt
// has a cancelled context, so on the next socket's first QR event it would
// close that socket.

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
)

// qrSocket is what the pairing loop needs from the WhatsApp client.
// bridgeQRSocket adapts *whatsmeow.Client to it.
type qrSocket interface {
	GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error)
	Connect() error
	Disconnect()
	IsConnected() bool
	// dropQRListeners removes every QR listener that GetQRChannel left.
	dropQRListeners()
}

// bridgeQRSocket is the WhatsApp client with the bridge's own event
// handler. whatsmeow does not expose a QR listener's id, so dropQRListeners
// removes every handler and adds the bridge's own back. It runs only between
// two attempts, on a closed and unpaired socket.
type bridgeQRSocket struct {
	*whatsmeow.Client
	handler whatsmeow.EventHandler
}

func (b bridgeQRSocket) dropQRListeners() {
	b.Client.RemoveEventHandlers()
	b.Client.AddEventHandler(b.handler)
}

// The bridge's settings. whatsmeow closes a login socket when its QR codes
// run out, about 160 s after the first one, so an attempt never needs more
// than pairingAttemptBound, and a phone code asked on a socket younger than
// pairPhoneFreshFor still has two minutes to be typed.
const (
	pairingAttemptBound = 3 * time.Minute
	pairingAttemptPause = 5 * time.Second
	pairPhoneFreshFor   = 40 * time.Second
)

type pairingLoopConfig struct {
	bound    time.Duration // the longest one attempt may take
	pause    time.Duration // between two attempts
	freshFor time.Duration // a live socket younger than this is fresh enough for a phone code
	logf     func(format string, args ...interface{})
	onCode   func(code string) // a QR code arrived (write the QR file)
	onEnd    func()            // an attempt ended without success (remove the QR file)
}

// errSocketNotLive: no login socket to WhatsApp came up in time for a phone
// code. The pairing listener answers it with 503.
var errSocketNotLive = errors.New("no live WhatsApp socket; try again in a minute")

type pairingLoop struct {
	sock qrSocket
	cfg  pairingLoopConfig

	wake    chan struct{} // ends the pause between attempts
	recycle chan struct{} // ends a live attempt, for a fresh socket

	mu        sync.Mutex
	live      bool          // the current socket is up and has shown a QR code
	liveSince time.Time     // when it did
	nextLive  chan struct{} // closed when the next socket goes live
}

func newPairingLoop(sock qrSocket, cfg pairingLoopConfig) *pairingLoop {
	return &pairingLoop{
		sock:     sock,
		cfg:      cfg,
		wake:     make(chan struct{}, 1),
		recycle:  make(chan struct{}, 1),
		nextLive: make(chan struct{}),
	}
}

func (l *pairingLoop) setLive(live bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if live == l.live {
		return
	}
	l.live = live
	if live {
		l.liveSince = time.Now()
		close(l.nextLive)
		l.nextLive = make(chan struct{})
	}
}

// isLive: the current login socket is up and has shown a QR code.
func (l *pairingLoop) isLive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.live && l.sock.IsConnected()
}

func signal1(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// ensureFresh returns nil once a login socket is live and younger than
// cfg.freshFor. With no live socket it wakes the loop; with a stale one it
// asks the loop for a fresh socket. It returns errSocketNotLive if none is
// ready before ctx ends. It never connects on its own: the loop owns the
// socket, and two Connect calls would race.
func (l *pairingLoop) ensureFresh(ctx context.Context) error {
	for {
		l.mu.Lock()
		live := l.live && l.sock.IsConnected()
		fresh := live && time.Since(l.liveSince) <= l.cfg.freshFor
		next := l.nextLive
		l.mu.Unlock()
		if fresh {
			return nil
		}
		if live {
			signal1(l.recycle)
		} else {
			signal1(l.wake)
		}
		select {
		case <-next:
		case <-ctx.Done():
			l.cfg.logf("Pair-phone: no live WhatsApp socket in time (503)")
			return errSocketNotLive
		}
	}
}

// attempt opens one socket and waits for its QR channel, for at most
// cfg.bound. It returns the outcome: "success", the QR channel's own end
// event ("timeout", "err-..."), "channel-closed", "bounded", "stopped",
// "qr-channel-error" or "connect-error". On any outcome but success the
// socket is closed.
func (l *pairingLoop) attempt(ctx context.Context, n int) (outcome string) {
	actx, cancel := context.WithTimeout(ctx, l.cfg.bound)
	defer cancel()
	select { // a recycle asked for an earlier socket is spent
	case <-l.recycle:
	default:
	}
	defer func() {
		l.setLive(false)
		if outcome != "success" {
			l.sock.Disconnect()
			l.sock.dropQRListeners()
			l.cfg.onEnd()
		}
	}()

	ch, err := l.sock.GetQRChannel(actx)
	if err != nil {
		l.cfg.logf("Pairing attempt %d: QR channel failed: %v", n, err)
		return "qr-channel-error"
	}
	if err := l.sock.Connect(); err != nil {
		l.cfg.logf("Pairing attempt %d: connect failed: %v", n, err)
		return "connect-error"
	}
	sawCode := false
	for {
		select {
		case evt, ok := <-ch:
			if !ok {
				return "channel-closed"
			}
			switch evt.Event {
			case whatsmeow.QRChannelEventCode:
				l.cfg.onCode(evt.Code)
				l.setLive(true)
				sawCode = true
			case whatsmeow.QRChannelSuccess.Event:
				return "success"
			case whatsmeow.QRChannelEventPasskeyRequest, whatsmeow.QRChannelEventPasskeyResponse:
				// not an end: the pairing goes on on this socket
			default:
				return evt.Event
			}
		case <-l.recycle:
			if !sawCode {
				// asked of an earlier socket, which ended on its own
				continue
			}
			return "recycled"
		case <-actx.Done():
			if ctx.Err() != nil {
				return "stopped"
			}
			return "bounded"
		}
	}
}

// run makes attempts until one pairs (true), maxAttempts is reached, or ctx
// ends (false). maxAttempts 0 means no limit: a remote person is waiting.
func (l *pairingLoop) run(ctx context.Context, maxAttempts int) bool {
	for n := 1; maxAttempts == 0 || n <= maxAttempts; n++ {
		l.cfg.logf("Connection attempt %d...", n)
		outcome := l.attempt(ctx, n)
		l.cfg.logf("Pairing attempt %d ended: %s", n, outcome)
		switch outcome {
		case "success":
			return true
		case "stopped":
			return false
		case "recycled":
			continue // a phone code is waiting for this socket: no pause
		}
		select {
		case <-time.After(l.cfg.pause):
		case <-l.wake:
		case <-ctx.Done():
			return false
		}
	}
	return false
}
