package track

import (
	"testing"
	"time"

	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTracker() (*Tracker, *clock) {
	c := &clock{t: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	return &Tracker{Now: c.now}, c
}

func TestWrongNeedsTimeAndProbes(t *testing.T) {
	tr, c := newTracker()
	tr.Observe("e", "s", futo.ProbeRejected)
	tr.Observe("e", "s", futo.ProbeRejected)
	c.advance(2 * time.Minute)
	if tr.Wrong("e", "s") {
		t.Fatal("wrong after two rejections")
	}
	if !tr.Suspected("e", "s") {
		t.Fatal("not suspected after two rejections")
	}
	tr.Observe("e", "s", futo.ProbeRejected)
	if !tr.Wrong("e", "s") {
		t.Fatal("not wrong after three rejections over two minutes")
	}

	tr2, c2 := newTracker()
	for range 5 {
		tr2.Observe("e", "s", futo.ProbeRejected)
	}
	c2.advance(30 * time.Second)
	if tr2.Wrong("e", "s") {
		t.Fatal("wrong within the first minute")
	}
}

func TestAcceptanceResets(t *testing.T) {
	tr, c := newTracker()
	tr.Observe("e", "s", futo.ProbeRejected)
	tr.Observe("e", "s", futo.ProbeRejected)
	c.advance(2 * time.Minute)
	tr.Observe("e", "s", futo.ProbeWorks)
	tr.Observe("e", "s", futo.ProbeRejected)
	if tr.Wrong("e", "s") {
		t.Fatal("wrong although a probe in between worked")
	}
}

func TestUnknownChangesNothing(t *testing.T) {
	tr, c := newTracker()
	tr.Observe("e", "s", futo.ProbeRejected)
	tr.Observe("e", "s", futo.ProbeUnknown)
	tr.Observe("e", "s", futo.ProbeRejected)
	c.advance(2 * time.Minute)
	tr.Observe("e", "s", futo.ProbeRejected)
	if !tr.Wrong("e", "s") {
		t.Fatal("an unknown probe reset the rejections")
	}
}

func TestCredentialsAreSeparate(t *testing.T) {
	tr, c := newTracker()
	for range 3 {
		tr.Observe("e", "old", futo.ProbeRejected)
	}
	c.advance(2 * time.Minute)
	if !tr.Wrong("e", "old") || tr.Wrong("e", "new") || tr.Wrong("other", "old") {
		t.Fatal("rejections leaked between credentials")
	}
}

func TestRotationLimits(t *testing.T) {
	tr, c := newTracker()
	if tr.RotationBlocked("e") != nil {
		t.Fatal("blocked before any rotation")
	}
	tr.Rotated("e", "new")
	if r := tr.RotationBlocked("e"); r == nil || r.Reason != ReasonRotationLimited {
		t.Fatalf("RotationBlocked() right after a rotation = %+v", r)
	}
	c.advance(RotationInterval)
	if r := tr.RotationBlocked("e"); r != nil {
		t.Fatalf("RotationBlocked() an interval later = %+v", r)
	}

	tr.Rotated("e", "newer")
	for range 3 {
		tr.Observe("e", "newer", futo.ProbeRejected)
		c.advance(time.Minute)
	}
	tr.Observe("e", "newer", futo.ProbeRejected)
	c.advance(RotationInterval)
	if r := tr.RotationBlocked("e"); r == nil || r.Reason != ReasonRotationStopped {
		t.Fatalf("RotationBlocked() after the rotation's own credential was rejected = %+v", r)
	}
}

func TestCreateHoldOff(t *testing.T) {
	tr, c := newTracker()
	if tr.CreateHeldOff("n") {
		t.Fatal("held off before any create")
	}
	tr.CreateUnknown("n")
	if !tr.CreateHeldOff("n") || tr.CreateHeldOff("other") {
		t.Fatal("hold-off wrong")
	}
	c.advance(CreateHoldOff)
	if tr.CreateHeldOff("n") {
		t.Fatal("still held off after the hold-off")
	}
}

func TestPending(t *testing.T) {
	tr, _ := newTracker()
	tr.Hold("e", "s1")
	if s, ok := tr.Pending("e"); !ok || s != "s1" {
		t.Fatal("not pending")
	}
	tr.Written("e", "s0")
	if _, ok := tr.Pending("e"); !ok {
		t.Fatal("writing another secret released the pending one")
	}
	tr.Written("e", "s1")
	if _, ok := tr.Pending("e"); ok {
		t.Fatal("still pending after it was written")
	}
}
