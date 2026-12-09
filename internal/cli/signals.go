package cli

import (
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
)

// sigHook is what runs when a SIGINT or a SIGTERM ends the command.
type sigHook struct {
	fn   func()
	code int // the exit code; -1: 128 + the signal's number
}

// onSignal holds the hooks registered: a command and the commands it runs in process (team dispatch starting a
// developer) each register theirs, and one signal runs them all.
var onSignal struct {
	sync.Mutex
	hooks   []*sigHook
	signals chan os.Signal
}

// atSignal registers fn to run when a SIGINT or a SIGTERM ends the command: the hooks run the last registered
// first, then the command exits with the code of the first one still registered (the outermost command's: one
// run in process keeps its caller's), -1 meaning 128 + the signal's number. It returns what unregisters it;
// with none registered, a signal does what it does by default.
func atSignal(code int, fn func()) (release func()) {
	h := &sigHook{fn: fn, code: code}
	onSignal.Lock()
	defer onSignal.Unlock()
	if onSignal.signals == nil {
		onSignal.signals = make(chan os.Signal, 1)
		go func() {
			for sig := range onSignal.signals {
				signalled(sig)
			}
		}()
	}
	if len(onSignal.hooks) == 0 {
		signal.Notify(onSignal.signals, syscall.SIGINT, syscall.SIGTERM)
	}
	onSignal.hooks = append(onSignal.hooks, h)
	return func() {
		onSignal.Lock()
		defer onSignal.Unlock()
		if i := slices.Index(onSignal.hooks, h); i >= 0 {
			onSignal.hooks = slices.Delete(onSignal.hooks, i, i+1)
		}
		if len(onSignal.hooks) == 0 {
			signal.Stop(onSignal.signals)
		}
	}
}

// signalled runs the hooks for the signal and ends the command.
func signalled(sig os.Signal) {
	onSignal.Lock()
	hooks := slices.Clone(onSignal.hooks)
	onSignal.Unlock()
	code := 128 + int(sig.(syscall.Signal))
	if len(hooks) > 0 && hooks[0].code >= 0 {
		code = hooks[0].code
	}
	for _, h := range slices.Backward(hooks) {
		h.fn()
	}
	os.Exit(code)
}
