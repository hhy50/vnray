package monitor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nakabonne/tstorage"
)

const (
	partitionTradeoffRetention = 7 * 24 * time.Hour
	partitionTradeoffPoints    = 120
)

var (
	partitionTradeoffDurations = []time.Duration{10 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour}
	partitionTradeoffWindows   = []time.Duration{time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 48 * time.Hour}
)

type partitionQueryResult struct {
	Window         string  `json:"window"`
	Points         int     `json:"points"`
	MeasuredRuns   int     `json:"measured_runs"`
	MinSeconds     float64 `json:"min_seconds"`
	MedianSeconds  float64 `json:"median_seconds"`
	P95Seconds     float64 `json:"p95_seconds"`
	AllocatedBytes uint64  `json:"allocated_bytes"`
	Digest         string  `json:"digest"`
}

type partitionTradeoffResult struct {
	PartitionMinutes int                    `json:"partition_minutes"`
	Partitions       int                    `json:"partitions"`
	Samples          int                    `json:"samples"`
	StoredSamples    int                    `json:"stored_samples"`
	DataBytes        int64                  `json:"data_bytes"`
	IndexBytes       int64                  `json:"index_bytes"`
	TotalBytes       int64                  `json:"total_bytes"`
	BytesPerSample   float64                `json:"bytes_per_sample"`
	WriteSeconds     float64                `json:"write_seconds"`
	OpenSeconds      float64                `json:"open_seconds"`
	Queries          []partitionQueryResult `json:"queries"`
}

type partitionTradeoffReport struct {
	Engine          string                    `json:"engine"`
	GoVersion       string                    `json:"go_version"`
	Platform        string                    `json:"platform"`
	CPUCount        int                       `json:"cpu_count"`
	Users           int                       `json:"users"`
	Samples         int                       `json:"samples"`
	IntervalSeconds int                       `json:"interval_seconds"`
	RetentionHours  int                       `json:"retention_hours"`
	Points          int                       `json:"points"`
	MeasuredRuns    int                       `json:"measured_runs"`
	First           time.Time                 `json:"first"`
	Last            time.Time                 `json:"last"`
	Results         []partitionTradeoffResult `json:"results"`
}

// TestHistoryPartitionTradeoff 对比不同分区时长在磁盘占用与查询耗时上的取舍。
// 采样序列固定，各分区时长写入完全相同的数值，因此查询结果必须逐字节一致。
func TestHistoryPartitionTradeoff(t *testing.T) {
	if os.Getenv("VNRAY_MONITOR_PARTITION") != "1" {
		t.Skip("set VNRAY_MONITOR_PARTITION=1 for the opt-in partition comparison")
	}
	root := os.Getenv("VNRAY_MONITOR_PARTITION_DIR")
	if root == "" {
		root = t.TempDir()
	}
	if os.Getenv("VNRAY_MONITOR_PARTITION_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHistoryPartitionTradeoff$", "-test.v", "-test.timeout=180m")
		cmd.Env = append(os.Environ(), "VNRAY_MONITOR_PARTITION_CHILD=1", "VNRAY_MONITOR_PARTITION_DIR="+root)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	samples := capacitySamples
	if raw := os.Getenv("VNRAY_MONITOR_PARTITION_SAMPLES"); raw != "" {
		var err error
		samples, err = strconv.Atoi(raw)
		if err != nil || samples < 2 || samples > capacitySamples {
			t.Fatalf("invalid sample count %q", raw)
		}
	}
	durations, err := partitionDurationsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	windows, err := partitionWindowsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	runs := 3
	if raw := os.Getenv("VNRAY_MONITOR_PARTITION_RUNS"); raw != "" {
		runs, err = strconv.Atoi(raw)
		if err != nil || runs < 1 || runs > 50 {
			t.Fatalf("invalid run count %q", raw)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("partition output directory must be empty")
	}
	g := newCapacityGenerator()
	first, last := g.next(0).SampledAt.Truncate(historyTimestampResolution), g.next(samples-1).SampledAt.Truncate(historyTimestampResolution)
	report := partitionTradeoffReport{
		Engine: "tstorage", GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		CPUCount: runtime.NumCPU(), Users: capacityUsers, Samples: samples, IntervalSeconds: 2,
		RetentionHours: int(partitionTradeoffRetention.Hours()), Points: partitionTradeoffPoints,
		MeasuredRuns: runs, First: first, Last: last,
	}
	paths := make([]string, 0, len(durations))
	for _, duration := range durations {
		path := filepath.Join(root, fmt.Sprintf("%dm", int(duration.Minutes())))
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("partition output must not exist: %s", path)
		}
		result := writePartitionData(t, path, duration, samples)
		result.PartitionMinutes = int(duration.Minutes())
		report.Results = append(report.Results, *result)
		paths = append(paths, path)
	}
	readers := make([]*History, len(paths))
	for i, path := range paths {
		opened := time.Now()
		readers[i] = newTradeoffHistory(t, path, durations[i], func() time.Time { return last })
		report.Results[i].OpenSeconds = time.Since(opened).Seconds()
	}
	defer func() {
		for _, reader := range readers {
			if err := reader.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	ids := make([]uint64, capacityUsers)
	for i := range ids {
		ids[i] = uint64(i + 1)
	}
	for i, reader := range readers {
		markers, err := reader.selectPoints(context.Background(), sampleMetric, nil, first.UnixMilli(), last.UnixMilli()+1)
		if err != nil {
			t.Fatal(err)
		}
		report.Results[i].StoredSamples = len(markers)
	}
	// 交错测量：按轮次轮询所有分区时长，单次系统抖动才会摊到全部配置上。
	digests := make(map[time.Duration]string, len(windows))
	for _, window := range windows {
		start := last.Add(-window)
		if start.Before(first) {
			start = first
		}
		pending := make([][]partitionQuerySample, len(readers))
		for run := 0; run <= runs; run++ {
			for i, reader := range readers {
				sample, err := runPartitionQuery(reader, start, last, ids)
				if err != nil {
					t.Fatalf("%dmin partition %s query: %v", report.Results[i].PartitionMinutes, window, err)
				}
				if run == 0 {
					continue
				}
				pending[i] = append(pending[i], sample)
			}
		}
		for i := range readers {
			query := summarizePartitionQuery(window, pending[i])
			if previous, ok := digests[window]; ok && previous != query.Digest {
				t.Fatalf("%dmin partition: %s query differs from other partition sizes", report.Results[i].PartitionMinutes, window)
			}
			digests[window] = query.Digest
			report.Results[i].Queries = append(report.Results[i].Queries, *query)
			t.Logf("%4dmin %8s min=%.4fs median=%.4fs p95=%.4fs points=%d",
				report.Results[i].PartitionMinutes, window, query.MinSeconds, query.MedianSeconds, query.P95Seconds, query.Points)
		}
	}
	if err := assertPartitionTradeoff(report.Results); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "report.json"), append(data, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	t.Logf("\n%s", partitionTradeoffMarkdown(report))
}

func partitionDurationsFromEnv() ([]time.Duration, error) {
	raw := os.Getenv("VNRAY_MONITOR_PARTITION_DURATIONS")
	if raw == "" {
		return slices.Clone(partitionTradeoffDurations), nil
	}
	var out []time.Duration
	for _, value := range strings.Split(raw, ",") {
		duration, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || duration < time.Minute || duration > partitionTradeoffRetention {
			return nil, fmt.Errorf("invalid partition duration %q", value)
		}
		out = append(out, duration)
	}
	return out, nil
}

func partitionWindowsFromEnv() ([]time.Duration, error) {
	raw := os.Getenv("VNRAY_MONITOR_PARTITION_WINDOWS")
	if raw == "" {
		return slices.Clone(partitionTradeoffWindows), nil
	}
	var out []time.Duration
	for _, value := range strings.Split(raw, ",") {
		window, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || window < 2*time.Second || window > partitionTradeoffRetention {
			return nil, fmt.Errorf("invalid query window %q", value)
		}
		out = append(out, window)
	}
	return out, nil
}

func writePartitionData(t *testing.T, path string, duration time.Duration, samples int) *partitionTradeoffResult {
	t.Helper()
	writer := newTradeoffHistory(t, path, duration, time.Now)
	started := time.Now()
	g := newCapacityGenerator()
	for i := range samples {
		if err := writer.Save(context.Background(), g.next(i)); err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
	}
	result := &partitionTradeoffResult{Samples: samples, WriteSeconds: time.Since(started).Seconds()}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		result.TotalBytes += info.Size()
		switch entry.Name() {
		case "data":
			result.DataBytes += info.Size()
		case "meta.json":
			result.IndexBytes += info.Size()
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			var meta struct {
				NumDataPoints int `json:"numDataPoints"`
			}
			if err := json.Unmarshal(data, &meta); err != nil {
				return err
			}
			if meta.NumDataPoints > 0 {
				result.Partitions++
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result.BytesPerSample = float64(result.TotalBytes) / float64(samples)
	return result
}

type partitionQuerySample struct {
	seconds        float64
	points         int
	digest         string
	allocatedBytes uint64
}

func runPartitionQuery(history *History, start, end time.Time, ids []uint64) (partitionQuerySample, error) {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	started := time.Now()
	rows, err := history.Read(context.Background(), start, end, partitionTradeoffPoints, ids)
	elapsed := time.Since(started)
	runtime.ReadMemStats(&after)
	if err != nil {
		return partitionQuerySample{}, err
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return partitionQuerySample{}, err
	}
	digest := sha256.Sum256(encoded)
	return partitionQuerySample{
		seconds:        elapsed.Seconds(),
		points:         len(rows),
		digest:         hex.EncodeToString(digest[:8]),
		allocatedBytes: after.TotalAlloc - before.TotalAlloc,
	}, nil
}

func summarizePartitionQuery(window time.Duration, samples []partitionQuerySample) *partitionQueryResult {
	result := &partitionQueryResult{Window: window.String(), MeasuredRuns: len(samples)}
	seconds := make([]float64, 0, len(samples))
	for _, sample := range samples {
		seconds = append(seconds, sample.seconds)
		result.Points = sample.points
		result.Digest = sample.digest
		result.AllocatedBytes = max(result.AllocatedBytes, sample.allocatedBytes)
	}
	result.MinSeconds = slices.Min(seconds)
	result.MedianSeconds = medianSeconds(seconds)
	result.P95Seconds = percentileSeconds(seconds, 0.95)
	return result
}

func medianSeconds(values []float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

func percentileSeconds(values []float64, percentile float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	index := int(percentile*float64(len(sorted))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

func newTradeoffHistory(t *testing.T, path string, duration time.Duration, now func() time.Time) *History {
	t.Helper()
	st, err := tstorage.NewStorage(
		tstorage.WithDataPath(path),
		tstorage.WithPartitionDuration(duration),
		tstorage.WithRetention(partitionTradeoffRetention),
		tstorage.WithTimestampPrecision(tstorage.Milliseconds),
		tstorage.WithWALBufferedSize(-1),
		tstorage.WithWriteTimeout(storageTimeout),
		tstorage.WithLogger(historyLogger{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return &History{gate: make(chan struct{}, 1), store: st, dir: path, retention: partitionTradeoffRetention, now: now}
}

func assertPartitionTradeoff(results []partitionTradeoffResult) error {
	if len(results) < 2 {
		return nil
	}
	base := results[0]
	for _, result := range results[1:] {
		if result.StoredSamples != base.StoredSamples {
			return fmt.Errorf("%dmin partition stored %d samples, want %d", result.PartitionMinutes, result.StoredSamples, base.StoredSamples)
		}
		if result.IndexBytes > base.IndexBytes {
			return fmt.Errorf("%dmin partition grew the index to %d bytes, want at most %d", result.PartitionMinutes, result.IndexBytes, base.IndexBytes)
		}
		if result.TotalBytes > base.TotalBytes {
			return fmt.Errorf("%dmin partition used %d bytes, want at most %d", result.PartitionMinutes, result.TotalBytes, base.TotalBytes)
		}
	}
	return nil
}

func partitionTradeoffMarkdown(report partitionTradeoffReport) string {
	var b strings.Builder
	b.WriteString("partition | partitions | data MiB | index MiB | total MiB | B/sample | write s | open s\n")
	b.WriteString("---: | ---: | ---: | ---: | ---: | ---: | ---: | ---:\n")
	for _, result := range report.Results {
		fmt.Fprintf(&b, "%d min | %d | %.2f | %.2f | %.2f | %.1f | %.1f | %.3f\n",
			result.PartitionMinutes, result.Partitions,
			float64(result.DataBytes)/(1<<20), float64(result.IndexBytes)/(1<<20), float64(result.TotalBytes)/(1<<20),
			result.BytesPerSample, result.WriteSeconds, result.OpenSeconds)
	}
	fmt.Fprintf(&b, "\npartition | %s\n", strings.Join(partitionWindowLabels(report.Results), " | "))
	fmt.Fprintf(&b, "---:|%s\n", strings.Repeat(" ---: |", len(partitionWindowLabels(report.Results))))
	for _, result := range report.Results {
		cells := make([]string, 0, len(result.Queries))
		for _, query := range result.Queries {
			cells = append(cells, fmt.Sprintf("%.0f (%.0f)", query.MinSeconds*1000, query.MedianSeconds*1000))
		}
		fmt.Fprintf(&b, "%d min | %s\n", result.PartitionMinutes, strings.Join(cells, " | "))
	}
	fmt.Fprintf(&b, "\nmin (median) ms，预热 1 次后测量 %d 次；按轮次轮询各配置，抖动均摊。\n", report.MeasuredRuns)
	return b.String()
}

func partitionWindowLabels(results []partitionTradeoffResult) []string {
	if len(results) == 0 {
		return nil
	}
	labels := make([]string, 0, len(results[0].Queries))
	for _, query := range results[0].Queries {
		labels = append(labels, query.Window)
	}
	return labels
}
