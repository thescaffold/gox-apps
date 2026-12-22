package tests

import (
	"testing"
	"time"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-packages/libs/core/events"
)

func noticesFor(h *created, owner string) int {
	n := 0
	for _, m := range h.all() {
		if d, _ := m["data"].(map[string]any); m["key"] == "new-sign-in" && d["owner"] == owner {
			n++
		}
	}
	return n
}

func TestNewDevice_TheFirstSignInFromAnotherDeviceIsTold(t *testing.T) {
	t.Setenv(auth.NewDeviceNoticeEnv, "true")
	r := newRig(t)
	bus := events.NewBus()
	heard := &created{}
	bus.Subscribe("apps.notification.message.new", heard.add)
	r.ctl.SetTrackerForTest(events.NewTrackerService(bus))
	u, _ := r.person("devices")

	laptop := deviceFrom(t, r.login(u, "")) // the first device ever: nothing to tell
	r.login(u, "x_ntx_device_id="+laptop)   // the same device again: nothing
	phone := deviceFrom(t, r.login(u, ""))  // another device: told
	r.login(u, "x_ntx_device_id="+phone)    // now known: nothing
	time.Sleep(200 * time.Millisecond)
	if n := noticesFor(heard, u.Email); n != 1 {
		t.Fatalf("%d new-sign-in notices, want 1", n)
	}
}

func TestNewDevice_OffByDefault(t *testing.T) {
	r := newRig(t)
	bus := events.NewBus()
	heard := &created{}
	bus.Subscribe("apps.notification.message.new", heard.add)
	r.ctl.SetTrackerForTest(events.NewTrackerService(bus))
	u, _ := r.person("nodevices")
	r.login(u, "")
	r.login(u, "")
	time.Sleep(200 * time.Millisecond)
	if n := noticesFor(heard, u.Email); n != 0 {
		t.Fatalf("%d notices with the setting off", n)
	}
}
