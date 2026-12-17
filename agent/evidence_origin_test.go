package agent

import (
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestClassifyEvidenceOrigin(t *testing.T) {
	if got := classifyEvidenceOrigin(db.ConfidenceInferred, nil); got != "inference" {
		t.Fatalf("inferred origin = %q", got)
	}
	if got := classifyEvidenceOrigin(db.ConfidenceObserved, nil); got != "external_claim" {
		t.Fatalf("text-only origin = %q", got)
	}
	if got := classifyEvidenceOrigin(db.ConfidenceObserved, &db.EvidenceMetadata{Sources: []db.EvidenceSource{{Type: "execution", ID: 1}}}); got != "worker_local_effect" {
		t.Fatalf("execution origin = %q", got)
	}
	if got := classifyEvidenceOrigin(db.ConfidenceObserved, &db.EvidenceMetadata{Sources: []db.EvidenceSource{{Type: "finding_binding", ID: 2}}}); got != "remote_target_observed" {
		t.Fatalf("binding origin = %q", got)
	}
}
