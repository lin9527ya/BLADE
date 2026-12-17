package traffic

import (
	"testing"
)

func TestPassiveHoneypotSignals(t *testing.T) {
	dir := t.TempDir()
	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	body := "<html><head><title>Welcome</title></head><body>" + string(make([]byte, 40)) + "static content same template</body></html>"
	insert := func(id, host, tmpl string, status, respLen int, head string) {
		_, err := tr.db.Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, 100, host, "GET", tmpl, "https://"+host+tmpl, status, "text/html", 1, respLen, tmpl)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tr.db.Exec(`INSERT INTO exchange_bodies(id,resp_head,resp_body) VALUES(?,?,?)`, id, head, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("1", "a.example", "/", 200, len(body), "HTTP/1.1 200 OK\r\nServer: cowrie\r\n")
	insert("2", "b.example", "/", 200, len(body), "HTTP/1.1 200 OK\r\nServer: nginx\r\n")
	insert("3", "b.example", "/x", 200, len(body), "HTTP/1.1 200 OK\r\nServer: apache\r\n")
	insert("4", "b.example", "/y", 200, len(body), "HTTP/1.1 200 OK\r\nServer: apache\r\n")

	signals, err := tr.PassiveHoneypotSignals(20)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range signals {
		got[s.Kind] = true
		if !s.ReviewOnly {
			t.Fatalf("signal must be review_only: %+v", s)
		}
	}
	for _, want := range []string{"honeypot_banner_keyword", "cross_host_template_repeat", "banner_inconsistency", "static_template_repeat"} {
		if !got[want] {
			t.Fatalf("missing signal %s in %+v", want, signals)
		}
	}
}
