package main

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"
)

func TestEvalOfflineGoldenCasesPassThresholds(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	casesDir := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "eval", "cases")
	cases, err := loadCases(casesDir)
	if err != nil {
		t.Fatalf("loadCases: %v", err)
	}
	if len(cases) < 30 {
		t.Fatalf("golden cases = %d, want >=30", len(cases))
	}
	outcomes := make([]evalOutcome, 0, len(cases))
	opts := evalRunOptions{Live: false}
	for _, c := range cases {
		outcomes = append(outcomes, runCase(context.Background(), c, opts))
	}
	for _, o := range outcomes {
		if !o.Passed {
			t.Fatalf("case %s failed: tags=%v", o.CaseID, o.Tags)
		}
	}
	m := computeMetrics(outcomes)
	if !thresholdsPass(m, defaultThresholds()) {
		t.Fatalf("metrics below thresholds: %+v", m)
	}
	if m.Recall < 0.999 || m.Precision < 0.999 || m.FalseAttributionRate != 0 ||
		m.BadDeadlineRate != 0 || m.DupRate != 0 {
		t.Fatalf("unexpected offline metrics: %+v", m)
	}
}
