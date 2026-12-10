package bench

import (
	"errors"
	"testing"
)

func TestBuildBenchmarkDisablesNativeArtifactCache(t *testing.T) {
	command, _, cleanup, err := prepareCommand(config{mode: "build", vex: "vex"}, "source.vx")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, arg := range command {
		if arg == "--no-cache" {
			return
		}
	}
	t.Fatalf("build benchmark command does not disable native cache: %#v", command)
}

func TestCollectSamplesExcludesWarmupAndKeepsRawSamples(t *testing.T) {
	calls := 0
	samples, err := collectTimedSamples(2, 3, func() (sample, error) {
		calls++
		return sample{ElapsedNS: int64(calls)}, nil
	})
	if err == nil {
		if len(samples) != 3 {
			t.Fatalf("len(samples) = %d, want 3", len(samples))
		}
	}
	if err != nil {
		t.Fatalf("collectTimedSamples() error = %v", err)
	}
	if calls != 5 {
		t.Fatalf("calls = %d, want 5 (2 warmups and 3 samples)", calls)
	}
	if samples[0].ElapsedNS != 3 || samples[2].ElapsedNS != 5 {
		t.Fatalf("samples = %+v, warmups leaked into raw sample list", samples)
	}
}

func TestSummarizeUsesMedianAndNearestRankP95(t *testing.T) {
	got := summarize([]int64{40, 10, 30, 20, 50})
	if got.MedianNS != 30 || got.P95NS != 50 {
		t.Fatalf("summary = %+v, want median 30 and p95 50", got)
	}
	even := summarize([]int64{10, 20, 40, 50})
	if even.MedianNS != 30 || even.P95NS != 50 {
		t.Fatalf("even summary = %+v, want median 30 and p95 50", even)
	}
}

func TestCollectSamplesStopsOnFailedCommand(t *testing.T) {
	calls := 0
	samples, err := collectTimedSamples(1, 4, func() (sample, error) {
		calls++
		if calls == 3 {
			return sample{}, errors.New("failed")
		}
		return sample{ElapsedNS: int64(calls)}, nil
	})
	if err == nil {
		t.Fatal("collectTimedSamples() error = nil, want failure")
	}
	if calls != 3 || len(samples) != 0 {
		t.Fatalf("calls=%d samples=%d, want stop on third call without partial result", calls, len(samples))
	}
}
