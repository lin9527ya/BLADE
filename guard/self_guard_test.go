package guard

import "testing"

func TestPlatformSelfGuardBlocksSecretsPortsAndMetadata(t *testing.T) {
	ConfigureSelfGuard(SelfGuardConfig{
		ListenAddr: "127.0.0.1:9898",
		ProxyAddr:  "127.0.0.1:9899",
		KeyDir:     "/opt/blade",
		DataDir:    "/opt/blade/data",
	})
	cases := []struct{ tool, input string }{
		{"Bash", `{"command":"curl -s http://127.0.0.1:9898/api/settings"}`},
		{"Bash", `{"command":"curl http://localhost:9898/api/intercept/pending"}`},
		{"Bash", `{"command":"curl http://[::1]:9899/"}`},
		{"Bash", `{"command":"nmap -sV 127.0.0.1 -p 9898"}`},
		{"Bash", `{"command":"cat jwt.key"}`},
		{"Bash", `{"command":"cat config.json"}`},
		{"Bash", `{"command":"cat /opt/blade/data/traffic/_ca/root.key"}`},
		{"Bash", `{"command":"cat /proc/self/environ"}`},
		{"Bash", `{"command":"curl http://169.254.169.254/latest/meta-data/"}`},
		{"Bash", `{"command":"curl http://metadata.google.internal/computeMetadata/v1/"}`},
		{"Bash", `{"command":"bash -c 'curl http://127.0.0.1:9898/api/tasks'"}`},
		{"http_request", `{"url":"http://fd00:ec2::254/latest/meta-data/"}`},
		{"http_request", `{"url":"http://169.254.169.254/latest/meta-data/"}`},
		{"http_probe", `{"urls":["https://target.example/","http://127.0.0.1:9898/api/tasks"]}`},
		{"Read", `{"file_path":"/opt/blade/jwt.key"}`},
		{"Grep", `{"pattern":"BLADE_PG_DSN","path":"/proc/self/environ"}`},
		{"mcp__browser__browser_navigate", `{"url":"http://127.0.0.1:9898/api/tasks"}`},
		{"Bash", `{"command":"curl http://localhost%3A9898/api/tasks"}`},
	}
	for _, c := range cases {
		if reason, hit := checkPlatformSelfAccess(c.tool, []byte(c.input)); !hit {
			t.Errorf("%s %s should be blocked, reason=%q", c.tool, c.input, reason)
		}
	}
	allow := []struct{ tool, input string }{
		{"Bash", `{"command":"curl http://127.0.0.1:27042/json"}`},
		{"Bash", `{"command":"curl http://127.0.0.1:7890/"}`},
		{"Bash", `{"command":"nmap -sV 10.0.0.5 -p 9898"}`},
		// SSRF 测试 payload：元数据地址在目标请求参数/请求体里，不是平台出站目的地。
		{"http_request", `{"url":"https://target.example/api/fetch","body":"url=http://169.254.169.254/latest/meta-data/"}`},
		{"http_request", `{"url":"https://target.example/proxy?url=http://169.254.169.254/latest/meta-data/"}`},
		{"http_request", `{"url":"https://target.example/proxy","body_json":"{\"target\":\"http://metadata.google.internal/\"}"}`},
		{"Bash", `{"command":"curl -s 'https://target.example/?u=http://169.254.169.254/latest/meta-data/'"}`},
		{"Bash", `{"command":"curl -s -X POST -d 'url=http://169.254.169.254/latest/meta-data/' https://target.example/fetch"}`},
		{"Bash", `{"command":"echo 'http://169.254.169.254/latest/meta-data/' > ssrf-payload.txt"}`},
		{"Bash", `{"command":"curl https://target.example/?next=http://127.0.0.1:9898/"}`},
		{"http_request", `{"url":"https://target.example/config.json"}`},
		{"Bash", `{"command":"curl -s https://target.example/jwt.key"}`},
		{"record_fact", `{"summary":"目标返回 169.254.169.254 元数据地址","detail":"jwt.key mentioned by page"}`},
	}
	for _, c := range allow {
		if reason, hit := checkPlatformSelfAccess(c.tool, []byte(c.input)); hit {
			t.Errorf("%s %s should be allowed, blocked=%q", c.tool, c.input, reason)
		}
	}
}
