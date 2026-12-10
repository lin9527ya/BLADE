package db

import "testing"

func TestPromptOriginRoundTrip(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	a, err := d.GetAgentByKey("planner")
	if err != nil || a == nil {
		t.Fatalf("planner: %v", err)
	}
	if _, err := d.SavePromptWithAppendOrigin(a.ID, "系统正文", "追加", "test system", "system", "system"); err != nil {
		t.Fatal(err)
	}
	body, _ := d.CurrentPrompt(a.ID)
	app, _ := d.CurrentPromptAppend(a.ID)
	origin, _ := d.CurrentPromptOrigin(a.ID)
	if body != "系统正文" || app != "追加" || origin != "system" {
		t.Fatalf("system round trip: body=%q app=%q origin=%q", body, app, origin)
	}
	if _, err := d.SavePromptWithAppendOrigin(a.ID, "用户正文", "", "test user", "ui", "user"); err != nil {
		t.Fatal(err)
	}
	body, _ = d.CurrentPrompt(a.ID)
	origin, _ = d.CurrentPromptOrigin(a.ID)
	if body != "用户正文" || origin != "user" {
		t.Fatalf("user round trip: body=%q origin=%q", body, origin)
	}
	vers, err := d.ListPromptVersions(a.ID)
	if err != nil || len(vers) < 2 || vers[0].Origin != "user" {
		t.Fatalf("versions result: %+v err=%v", vers, err)
	}
}
