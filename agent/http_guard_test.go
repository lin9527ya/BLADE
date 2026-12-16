package agent

import (
	"context"
	"net/url"
	"testing"
)

func TestValidateInitialHTTPTargetMetadataBlocked(t *testing.T) {
	ts := &ToolSet{}
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://169.254.170.2/v2/credentials",
	} {
		u, _ := url.Parse(raw)
		if err := ts.validateInitialHTTPTarget(context.Background(), u); err == nil {
			t.Errorf("expected metadata URL blocked: %s", raw)
		}
	}
	u, _ := url.Parse("http://127.0.0.1:27042/json")
	if err := ts.validateInitialHTTPTarget(context.Background(), u); err != nil {
		t.Fatalf("local target should not be blocked by metadata guard: %v", err)
	}
}
