package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
)

type evalReport struct {
	Mode       string         `json:"mode"`
	Status     string         `json:"status"`
	Metrics    evalMetrics    `json:"metrics"`
	Thresholds evalThresholds `json:"thresholds"`
	Cases      []evalOutcome  `json:"cases"`
}

func main() {
	casesDir := flag.String("cases", "../eval/cases", "directory containing anonymized golden case JSON files")
	live := flag.Bool("live", false, "opt-in live evaluation using EVAL_LLM_* environment variables")
	flag.Parse()

	opts := evalRunOptions{Live: *live}
	if *live {
		// Live mode reads ONLY these environment variables. Values are never
		// persisted or printed; missing values are reported by variable name.
		opts.BaseURL = strings.TrimSpace(os.Getenv("EVAL_LLM_BASE_URL"))
		opts.Model = strings.TrimSpace(os.Getenv("EVAL_LLM_MODEL"))
		opts.APIKey = strings.TrimSpace(os.Getenv("EVAL_LLM_API_KEY"))
		opts.Backend = strings.ToLower(strings.TrimSpace(os.Getenv("EVAL_LLM_BACKEND")))
		if opts.Backend == "" {
			opts.Backend = "openai_compatible"
		}
		if opts.BaseURL == "" || opts.Model == "" || opts.APIKey == "" {
			fmt.Fprintln(os.Stderr, "live mode requires EVAL_LLM_BASE_URL, EVAL_LLM_MODEL and EVAL_LLM_API_KEY")
			os.Exit(2)
		}
	}

	cases, err := loadCases(*casesDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "eval-runner:", err.Error())
		os.Exit(2)
	}
	outcomes := make([]evalOutcome, 0, len(cases))
	ctx := context.Background()
	for _, c := range cases {
		outcomes = append(outcomes, runCase(ctx, c, opts))
	}
	metrics := computeMetrics(outcomes)
	thresholds := defaultThresholds()
	status := "PASS"
	if !thresholdsPass(metrics, thresholds) {
		status = "FAIL"
	}
	mode := "offline"
	if *live {
		mode = "live"
	}
	for _, o := range outcomes {
		if !o.Passed {
			status = "FAIL"
			break
		}
	}
	report := evalReport{
		Mode: mode, Status: status, Metrics: metrics, Thresholds: thresholds, Cases: outcomes,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(report)

	fmt.Printf("EVAL mode=%s status=%s cases=%d/%d recall=%.4f precision=%.4f false_attribution_rate=%.4f bad_deadline_rate=%.4f dup_rate=%.4f failure_rate=%.4f p95_latency_ms=%.1f\n",
		mode, status, metrics.CasesPassed, metrics.Cases, metrics.Recall, metrics.Precision,
		metrics.FalseAttributionRate, metrics.BadDeadlineRate, metrics.DupRate, metrics.FailureRate, metrics.P95LatencyMS)
	for _, o := range outcomes {
		result := "PASS"
		if !o.Passed {
			result = "FAIL"
		}
		tagText := "-"
		if len(o.Tags) > 0 {
			tagText = strings.Join(o.Tags, ",")
		}
		fmt.Printf("CASE %-44s %-24s %s ms=%.1f tags=%s\n", o.CaseID, o.Category, result, o.DurationMS, tagText)
	}
	if status != "PASS" {
		os.Exit(1)
	}
}
