package traffic

import (
	"bytes"
	"strings"
	"testing"
)

func TestPillar5PassiveHoneypotNoFalsePositiveOnDistinctBodies(t *testing.T) {
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	insert := func(id, host, tmpl string, body []byte) {
		if _, err := tr.db.Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, 100, host, "GET", tmpl, "https://"+host+tmpl, 200, "text/html", 1, len(body), ""); err != nil {
			t.Fatal(err)
		}
		if _, err := tr.db.Exec(`INSERT INTO exchange_bodies(id,resp_head,resp_body) VALUES(?,?,?)`, id, "HTTP/1.1 200 OK\r\nServer: nginx\r\n", body); err != nil {
			t.Fatal(err)
		}
	}

	// 3 distinct URLs on the same host returning 3 distinct bodies: NOT a static template repeat.
	for i, p := range []string{"/home", "/products", "/profile"} {
		body := []byte(strings.Repeat("unique page content for "+p+" #"+string(rune('A'+i))+" ", 5))
		insert("real-"+string(rune('1'+i)), "real.example.test", p, body)
	}
	sigs, err := tr.PassiveHoneypotSignals(20)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sigs {
		if s.Kind == "static_template_repeat" && s.Host == "real.example.test" {
			t.Fatalf("unexpected static_template_repeat false positive on distinct bodies: %+v", s)
		}
	}

	// 3 distinct URLs on a decoy host returning the EXACT same body: SHOULD trigger.
	sameBody := []byte(strings.Repeat("identical decoy html template body content ", 5))
	for i, p := range []string{"/a", "/b", "/c"} {
		insert("decoy-"+string(rune('1'+i)), "decoy.example.test", p, sameBody)
	}
	sigs, err = tr.PassiveHoneypotSignals(20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range sigs {
		if s.Kind == "static_template_repeat" && s.Host == "decoy.example.test" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected static_template_repeat for decoy.example.test, got %+v", sigs)
	}
}

func TestPillar5SpillDedupPreservesInlinePreview(t *testing.T) {
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	largeBody := bytes.Repeat([]byte("hello-inline-preview-"), (maxInlineBody/20)+50)
	first := tr.spill(largeBody, "text/plain")
	if first.hash == "" || len(first.inline) == 0 {
		t.Fatalf("first spill should set hash and inline preview: hash=%q inline=%d", first.hash, len(first.inline))
	}
	tr.retainInflightBlob(first.hash, -1)

	second := tr.spill(largeBody, "text/plain")
	if second.hash != first.hash {
		t.Fatalf("dedup spill hash mismatch: got %q want %q", second.hash, first.hash)
	}
	if len(second.inline) == 0 {
		t.Fatalf("dedup spill hit lost inline preview")
	}
	tr.retainInflightBlob(second.hash, -1)
}
