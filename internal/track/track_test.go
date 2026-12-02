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
	return New(c.now, 0), c
}

func TestWrongNeedsRejectionsSpanningTheInterval(t *testing.T) {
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
}

func TestWaitingDoesNotMakeRejectionsSpan(t *testing.T) {
	tr, c := newTracker()
	for range 5 {
		tr.Observe("e", "s", futo.ProbeRejected)
	}
	c.advance(30 * time.Second)
	if tr.Wrong("e", "s") {
		t.Fatal("wrong within the first minute")
	}
	c.advance(time.Hour)
	if tr.Wrong("e", "s") {
		t.Fatal("wrong without a rejection after the first minute")
	}
	tr.Observe("e", "s", futo.ProbeUnknown)
	if tr.Wrong("e", "s") {
		t.Fatal("an unknown probe counted as a rejection")
	}
	tr.Observe("e", "s", futo.ProbeRejected)
	if !tr.Wrong("e", "s") {
		t.Fatal("not wrong after a rejection a minute after the first")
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

func TestUnknownKeepsRejections(t *testing.T) {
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
	tr.Observe("e", "old", futo.ProbeRejected)
	tr.Observe("e", "old", futo.ProbeRejected)
	c.advance(2 * time.Minute)
	tr.Observe("e", "old", futo.ProbeRejected)
	if !tr.Wrong("e", "old") || tr.Wrong("e", "new") || tr.Wrong("other", "old") {
		t.Fatal("rejections leaked between credentials")
	}
}

func rejectUntilWrong(tr *Tracker, c *clock, endpointID, secret string) {
	for range ConfirmProbes {
		tr.Observe(endpointID, secret, futo.ProbeRejected)
		c.advance(ConfirmAfter)
	}
}

func TestRotationLimited(t *testing.T) {
	tr, c := newTracker()
	if tr.RotationLimited("e") != nil {
		t.Fatal("limited before any rotation")
	}
	tr.Rotated("e", "new")
	if r := tr.RotationLimited("e"); r == nil || r.Reason != ReasonRotationLimited {
		t.Fatalf("RotationLimited() right after a rotation = %+v", r)
	}
	if tr.RotationLimited("other") != nil {
		t.Fatal("another endpoint is limited")
	}
	c.advance(RotationInterval)
	if r := tr.RotationLimited("e"); r != nil {
		t.Fatalf("RotationLimited() an interval later = %+v", r)
	}
	if tr.RotationStopped("e") != nil {
		t.Fatal("stopped without any rejection")
	}
}

func TestRotationStopped(t *testing.T) {
	tr, c := newTracker()
	tr.Rotated("e", "old")
	rejectUntilWrong(tr, c, "e", "unrelated")
	if tr.RotationStopped("e") != nil {
		t.Fatal("stopped by rejections of a credential the rotation didn't return")
	}

	tr.Rotated("e", "new")
	rejectUntilWrong(tr, c, "e", "new")
	if r := tr.RotationStopped("e"); r == nil || r.Reason != ReasonRotationStopped {
		t.Fatalf("RotationStopped() after the rotation's own credential was rejected = %+v", r)
	}
	tr.Rotated("e", "newer")
	c.advance(24 * time.Hour)
	if tr.RotationStopped("e") == nil {
		t.Fatal("a later rotation or time cleared the stop")
	}
	if tr.RotationStopped("other") != nil {
		t.Fatal("another endpoint is stopped")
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

func TestNewRepositoriesHeldOffAfterStart(t *testing.T) {
	tr, c := newTracker()
	if !tr.NewRepositoriesHeldOff() {
		t.Fatal("not held off at start")
	}
	c.advance(CreateHoldOff - time.Second)
	if !tr.NewRepositoriesHeldOff() {
		t.Fatal("not held off just before the hold-off ends")
	}
	c.advance(time.Second)
	if tr.NewRepositoriesHeldOff() {
		t.Fatal("still held off after the hold-off")
	}
}

func TestCustomHoldOff(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	tr := New(c.now, time.Minute)
	tr.CreateUnknown("n")
	c.advance(time.Minute)
	if tr.NewRepositoriesHeldOff() || tr.CreateHeldOff("n") {
		t.Fatal("held off past a custom hold-off")
	}
}

func TestKnown(t *testing.T) {
	tr, _ := newTracker()
	if _, _, ok := tr.Known("e"); ok {
		t.Fatal("known before any credential")
	}
	tr.Remember("e", "s1")
	tr.Remember("e", "s2")
	if s, holder, ok := tr.Known("e"); !ok || s != "s2" || holder != "" {
		t.Fatalf("Known() = %q, %q, %v", s, holder, ok)
	}
	tr.Delivered("e", "s1", "ns/old")
	tr.Delivered("e", "s2", "ns/a")
	tr.Delivered("e", "s2", "ns/b")
	if s, holder, _ := tr.Known("e"); s != "s2" || holder != "ns/a" {
		t.Fatalf("Known() = %q, %q", s, holder)
	}
	tr.Remember("e", "s3")
	if _, holder, _ := tr.Known("e"); holder != "" {
		t.Fatalf("a new credential kept the holder %q", holder)
	}
}

func TestRotationUnknownIsLimited(t *testing.T) {
	tr, c := newTracker()
	tr.Remember("e", "old")
	tr.RotationUnknown("e")
	if _, _, ok := tr.Known("e"); ok {
		t.Fatal("still knows the credential from before")
	}
	if tr.RotationLimited("e") == nil {
		t.Fatal("not limited after a rotation with an unknown outcome")
	}
	rejectUntilWrong(tr, c, "e", "")
	if tr.RotationStopped("e") != nil {
		t.Fatal("stopped by a rotation whose secret was never returned")
	}
	c.advance(RotationInterval)
	if tr.RotationLimited("e") != nil {
		t.Fatal("still limited an interval later")
	}
}
