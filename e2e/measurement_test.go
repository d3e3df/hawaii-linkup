//go:build e2e

package e2e

import (
	"context"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

const loadPage = me + "/recommendations?interest=load&limit=50"
const loadFixture = `
INSERT INTO users (id,name,age,city,interests,active)
VALUES ('u200','Load runner',24,'Казань',
    ARRAY(SELECT format('interest-%s', n) FROM generate_series(1,128) n), true);
INSERT INTO users (id,name,age,city,interests,active)
SELECT 'u' || i, 'Load candidate ' || i, 26,
    (ARRAY['Казань', 'Москва', 'Пермь'])[1 + i % 3],
    ARRAY['load'] || ARRAY(
        SELECT CASE WHEN n > i % 5 THEN format('interest-%s', n) ELSE format('other-%s', n) END
        FROM generate_series(1,128) n),
    true
FROM generate_series(201,300) i;`

func TestMeasureHTTPRecommendations(t *testing.T) {
	if os.Getenv("LINKUP_MEASURE") != "1" {
		t.Skip("set LINKUP_MEASURE=1 to run the load experiment")
	}
	s := startDatabase(t)
	s.startServices(t)
	s.query(t, "linkup", loadFixture)
	var reference []object
	t.Log("clients workers run p50_ms p95_ms ok_per_s failures peak_features_per_request")
	for _, clients := range []int{1, 4} {
		for _, workers := range []int{1, 2, 4} {
			env := []string{"LINKUP_FEATURE_WORKERS=" + strconv.Itoa(workers), "LINKUP_LOG_LEVEL=debug"}
			out, err := s.runCompose(t.Context(), time.Minute, "", env, "up", "-d", "--no-deps", "--force-recreate", "backend")
			if err != nil {
				t.Fatalf("set workers: %v: %s", err, safeOutput(out))
			}
			s.backend = s.url(t, "backend", "8080")
			s.wait(t, s.backend+"/readyz", "", 200, "")
			pages := s.loadPages(t)
			if reference == nil {
				reference = pages
			} else if !reflect.DeepEqual(reference, pages) {
				t.Fatalf("pages changed at %d workers and %d clients", workers, clients)
			}
			for repeat := 1; repeat <= 3; repeat++ {
				s.reportRun(t, clients, workers, repeat)
			}
		}
	}
}

func (s *stack) reportRun(t *testing.T, clients, workers, repeat int) {
	t.Helper()
	samples, elapsed := s.measureHTTP(t.Context(), clients)
	peak, failures := s.featurePeak(t, samples)
	durations := make([]time.Duration, 0, len(samples))
	for _, sample := range samples {
		durations = append(durations, sample.duration)
	}
	slices.Sort(durations)
	t.Logf("%d %d %d %.3f %.3f %.1f %d %d", clients, workers, repeat, durations[49].Seconds()*1000, durations[94].Seconds()*1000, float64(len(samples)-failures)/elapsed.Seconds(), failures, peak)
	if failures != 0 || peak < 1 || peak > workers {
		t.Fatalf("unexpected failures=%d peak=%d workers=%d", failures, peak, workers)
	}
}

func (s *stack) loadPages(t *testing.T) []object {
	t.Helper()
	pages := make([]object, 0, 2)
	seen := map[string]bool{}
	for _, offset := range []string{"0", "50"} {
		r := s.wait(t, s.backend+loadPage+"&offset="+offset, "u200", 200, "remote")
		pageIDs := ids(t, r)
		equal(t, "page length", len(pageIDs), 50)
		for _, id := range pageIDs {
			if seen[id] {
				t.Fatalf("duplicate profile %s", id)
			}
			seen[id] = true
		}
		pages = append(pages, r.body)
	}
	return pages
}

type httpSample struct {
	duration time.Duration
	id       string
}

func (s *stack) measureHTTP(ctx context.Context, clients int) ([]httpSample, time.Duration) {
	const requests = 100
	samples := make([]httpSample, requests)
	var group sync.WaitGroup
	start := make(chan struct{})
	for client := range clients {
		group.Go(func() {
			<-start
			for i := client; i < requests; i += clients {
				before := time.Now()
				r, err := s.request(ctx, "GET", s.backend+loadPage, "u200", nil)
				samples[i].duration = time.Since(before)
				if err == nil && r.status == 200 && r.body["ranking"] == "remote" {
					samples[i].id = r.id
				}
			}
		})
	}
	before := time.Now()
	close(start)
	group.Wait()
	return samples, time.Since(before)
}

var peakLine = regexp.MustCompile(`request_id=([0-9a-f]+).*feature_peak=([0-9]+)`)

func (s *stack) featurePeak(t *testing.T, samples []httpSample) (int, int) {
	t.Helper()
	pending := make(map[string]bool)
	failures := 0
	for _, sample := range samples {
		if sample.id == "" {
			failures++
			continue
		}
		pending[sample.id] = true
	}
	var peak int
	deadline := time.Now().Add(10 * time.Second)
	for len(pending) > 0 {
		logs := s.compose(t, "logs", "--no-color", "backend")
		peak = max(peak, collectPeaks(t, logs, pending))
		if len(pending) > 0 {
			if time.Now().After(deadline) {
				t.Fatalf("missing feature_peak for %d requests", len(pending))
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	return peak, failures
}

func collectPeaks(t *testing.T, logs string, pending map[string]bool) int {
	t.Helper()
	var peak int
	for _, match := range peakLine.FindAllStringSubmatch(logs, -1) {
		if pending[match[1]] {
			n, err := strconv.Atoi(match[2])
			if err != nil {
				t.Fatal(err)
			}
			peak = max(peak, n)
			delete(pending, match[1])
		}
	}
	return peak
}
