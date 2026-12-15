package agent

import "testing"

func TestSlotPrefixWorkerSessionSwitch(t *testing.T) {
	t.Setenv("BLADE_WORKER_SLOT_PREFIX", "")
	if slotPrefixWorkerSession() {
		t.Fatal("slot prefix mode should be off by default")
	}
	for _, v := range []string{"1", "true", "YES", "on"} {
		t.Setenv("BLADE_WORKER_SLOT_PREFIX", v)
		if !slotPrefixWorkerSession() {
			t.Fatalf("value %q should enable slot prefix mode", v)
		}
	}
	t.Setenv("BLADE_WORKER_SLOT_PREFIX", "0")
	if slotPrefixWorkerSession() {
		t.Fatal("0 should disable slot prefix mode")
	}
}
