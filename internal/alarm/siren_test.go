package alarm

import (
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeRadio records what the driver sends the siren, from its timers too.
type fakeRadio struct {
	mu     sync.Mutex
	absent bool
	calls  []string
}

func (f *fakeRadio) record(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	return nil
}

func (f *fakeRadio) Present() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.absent
}

func (f *fakeRadio) leaveOut() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.absent = true
}

func (f *fakeRadio) Arm(night, delayed bool) error {
	call := "arm"
	if night {
		call += " night"
	}
	if delayed {
		call += " delayed"
	}
	return f.record(call)
}
func (f *fakeRadio) EntryDelay() error   { return f.record("entry delay") }
func (f *fakeRadio) Alert() error        { return f.record("alert") }
func (f *fakeRadio) Wail() error         { return f.record("wail") }
func (f *fakeRadio) Disarm() error       { return f.record("disarm") }
func (f *fakeRadio) RequestState() error { return f.record("state?") }

func sent(t *testing.T, r *fakeRadio, want ...string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.calls, want) {
		t.Errorf("sent %q, want %q", r.calls, want)
	}
	r.calls = nil
}

// TestDriverLeavesTheSirenUntilTold: just after a start, a siren that
// holds an alarm (raised while the camera was down) is left as it is.
func TestDriverLeavesTheSirenUntilTold(t *testing.T) {
	r := &fakeRadio{}
	d := NewSirenDriver(r, nil)
	for _, s := range []SirenState{SirenAlertOver, SirenOff, SirenArmed} {
		d.HandleReport(s)
	}
	sent(t, r)
}

// TestDriverArming: armed from off; an arming while its state is not known
// waits for its report, exit delay kept; a siren holding an alarm keeps it; one armed for
// another mode, or for a mode not known, is armed again.
func TestDriverArming(t *testing.T) {
	r := &fakeRadio{}
	d := NewSirenDriver(r, nil)
	d.Arm(false, true)
	sent(t, r, "state?")
	d.HandleReport(SirenOff)
	sent(t, r, "arm delayed") // the arming that waited keeps its exit delay
	d.HandleReport(SirenArmed)

	d.HandleReport(SirenArmed)
	d.Arm(false, false)
	sent(t, r)
	d.Arm(true, false)
	sent(t, r, "disarm", "arm night")

	d.HandleReport(SirenAlertOver)
	d.Arm(false, false)
	sent(t, r)

	// An immediate arming ends an exit delay of the same mode.
	d.Disarm()
	d.Arm(false, true)
	sent(t, r, "disarm", "arm delayed")
	d.Arm(false, true)
	sent(t, r)
	d.Arm(false, false)
	sent(t, r, "disarm", "arm")

	r2 := &fakeRadio{}
	d2 := NewSirenDriver(r2, nil)
	d2.HandleReport(SirenArmed) // armed before the start, masks not known
	d2.Arm(false, false)
	sent(t, r2, "disarm", "arm")
}

// TestDriverReconciles: off while wanted armed (rebooted, an arming lost),
// armed again, not more than every rearmEvery; armed while wanted off,
// disarmed. A late report of our own disarming re-arms nothing it should
// not: the siren takes an arming only when off, and is armed already.
func TestDriverReconciles(t *testing.T) {
	r := &fakeRadio{}
	d := NewSirenDriver(r, nil)
	d.HandleReport(SirenOff)
	d.Arm(true, false)
	sent(t, r, "arm night")
	d.HandleReport(SirenOff)
	sent(t, r, "arm night")
	d.HandleReport(SirenOff)
	sent(t, r)

	d.Disarm()
	sent(t, r, "disarm")
	d.HandleReport(SirenArmed)
	sent(t, r, "disarm")
	d.HandleReport(SirenTest)
	sent(t, r)

	// Armed while wanted off, and that disarming may be lost too: an arming
	// sends it again.
	d.HandleReport(SirenArmed)
	sent(t, r, "disarm")
	d.Arm(false, false)
	sent(t, r, "disarm", "arm")
}

// TestDriverAlert: the alert and the full-power test sound both go, each
// taken only in its state; nothing goes without a siren in the alarm, but
// a disarm always does, and a siren found armed then is disarmed.
func TestDriverAlert(t *testing.T) {
	r := &fakeRadio{}
	d := NewSirenDriver(r, nil)
	d.Alert()
	sent(t, r, "alert", "wail")

	r.leaveOut()
	d.Arm(false, false)
	d.EntryDelay()
	d.Alert()
	sent(t, r)
	d.Disarm()
	sent(t, r, "disarm")
	d.HandleReport(SirenArmed)
	sent(t, r, "disarm")
}

// TestDriverAsksForAMissingReport: a command without a report has the siren
// asked for its state until it answers, a few times at most, and the answer
// brings it back to the wanted state like any report.
func TestDriverAsksForAMissingReport(t *testing.T) {
	wait := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
	for name, run := range map[string]func(*testing.T, *fakeRadio, *SirenDriver){
		"arming confirmed": func(t *testing.T, r *fakeRadio, d *SirenDriver) {
			d.HandleReport(SirenArmed)
			wait(time.Minute)
			sent(t, r)
		},
		"report lost": func(t *testing.T, r *fakeRadio, d *SirenDriver) {
			wait(confirmEvery)
			sent(t, r, "state?")
			d.HandleReport(SirenArmed)
			wait(time.Minute)
			sent(t, r)
		},
		"arming lost": func(t *testing.T, r *fakeRadio, d *SirenDriver) {
			wait(confirmEvery)
			d.HandleReport(SirenOff)
			sent(t, r, "state?", "arm")
			wait(confirmEvery) // the new arming is checked too
			sent(t, r, "state?")
			d.HandleReport(SirenArmed)
			wait(time.Minute)
			sent(t, r)
		},
		"re-arming put off, its answer lost": func(t *testing.T, r *fakeRadio, d *SirenDriver) {
			d.HandleReport(SirenOff)
			d.HandleReport(SirenOff)
			sent(t, r, "arm")
			wait(rearmEvery)
			sent(t, r, "state?")
			wait(confirmEvery)
			sent(t, r, "state?")
			d.HandleReport(SirenOff)
			sent(t, r, "arm")
		},
		"mute, then a new command": func(t *testing.T, r *fakeRadio, d *SirenDriver) {
			wait(time.Minute)
			sent(t, r, slices.Repeat([]string{"state?"}, confirmTries)...)
			d.Disarm()
			wait(confirmEvery)
			sent(t, r, "disarm", "state?")
		},
		"disarming lost": func(t *testing.T, r *fakeRadio, d *SirenDriver) {
			wait(confirmEvery / 2)
			d.Disarm()
			wait(confirmEvery / 2) // the arming is not checked any more
			sent(t, r, "disarm")
			wait(confirmEvery / 2)
			sent(t, r, "state?")
			d.HandleReport(SirenArmed)
			sent(t, r, "disarm")
			d.HandleReport(SirenOff)
			wait(time.Minute)
			sent(t, r)
		},
		"entry delay and alert": func(t *testing.T, r *fakeRadio, d *SirenDriver) {
			d.HandleReport(SirenArmed)
			d.EntryDelay()
			wait(confirmEvery)
			sent(t, r, "entry delay", "state?")
			d.HandleReport(SirenEntryDelay)
			d.Alert()
			wait(confirmEvery)
			sent(t, r, "alert", "wail", "state?")
			d.HandleReport(SirenAlert)
			wait(time.Minute)
			sent(t, r)
		},
		"left out meanwhile": func(t *testing.T, r *fakeRadio, d *SirenDriver) {
			r.leaveOut()
			wait(time.Minute)
			sent(t, r)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &fakeRadio{}
				d := NewSirenDriver(r, nil)
				d.HandleReport(SirenOff)
				d.Arm(false, false)
				sent(t, r, "arm")
				run(t, r, d)
			})
		})
	}
}

// TestDriverAsksAgainBeforeArming: an arming waits for the state of a siren
// not heard yet, and is not forgotten if the first answer gets lost.
func TestDriverAsksAgainBeforeArming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRadio{}
		d := NewSirenDriver(r, nil)
		d.Arm(false, true)
		sent(t, r, "state?")
		time.Sleep(confirmEvery)
		synctest.Wait()
		sent(t, r, "state?")
		d.HandleReport(SirenOff)
		sent(t, r, "arm delayed")
	})
}
