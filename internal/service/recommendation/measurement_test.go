package recommendation

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	domain "hawaii-linkup/internal/domain/models"
	"hawaii-linkup/internal/ranking"
	"hawaii-linkup/internal/service/feed"
)

type measurementCatalog struct {
	actor  domain.RecommendationProfile
	users  []domain.RecommendationProfile
	cities map[string]uint32
}

func (c measurementCatalog) RecommendationWindow(context.Context, string, string, int) (domain.RecommendationProfile, []domain.RecommendationProfile, error) {
	return c.actor, c.users, nil
}

func (c measurementCatalog) CityActivity(context.Context, []string) (map[string]uint32, error) {
	return c.cities, nil
}

func TestMeasureRecommendationModes(t *testing.T) {
	if os.Getenv("LINKUP_MEASURE") != "1" {
		t.Skip("set LINKUP_MEASURE=1 to run the load experiment")
	}
	catalog := loadCatalog()
	ranker := rankFunc(func(_ context.Context, features []ranking.Feature) ([]string, error) {
		return ranking.Order(features), nil
	})
	query := feed.Query{Interest: "load", Limit: 50}
	reference, err := NewService(catalog, ranker, 1, 500*time.Millisecond).Page(t.Context(), "u200", query)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s/%s %s GOMAXPROCS=%d; 100 candidates, 128 interests, budgets request=2s rank=500ms",
		runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.GOMAXPROCS(0))
	t.Log("clients workers run p50_ms p95_ms ok_per_s failures peak_features_per_request")
	for _, clients := range []int{1, 4} {
		for _, workers := range []int{1, 2, 4} {
			service := NewService(catalog, ranker, workers, 500*time.Millisecond)
			for _, offset := range []int{0, 50} {
				pageQuery := feed.Query{Interest: "load", Limit: 50, Offset: offset}
				checkMeasurementPage(t, service, catalog, ranker, pageQuery)
			}
			for run := 1; run <= 3; run++ {
				timing := measurePages(t.Context(), service, query, clients, 240)
				t.Logf("%d %d %d %.3f %.3f %.1f %d %d", clients, workers, run,
					timing.p50, timing.p95, timing.throughput, timing.failures, timing.peak)
				if timing.failures != 0 {
					t.Fatalf("run had %d failures", timing.failures)
				}
			}
		}
	}
	t.Logf("first ranked profile: %s", reference.Cards[0].User.ID)
}

func checkMeasurementPage(t *testing.T, service *Service, catalog measurementCatalog, ranker Ranker, query feed.Query) {
	t.Helper()
	reference := NewService(catalog, ranker, 1, 500*time.Millisecond)
	want, err := reference.Page(t.Context(), "u200", query)
	if err != nil {
		t.Fatal(err)
	}
	got, err := service.Page(t.Context(), "u200", query)
	if err != nil || got.Mode != want.Mode || !reflect.DeepEqual(got.Cards, want.Cards) {
		t.Fatalf("worker counts produced different pages at offset %d: %v", query.Offset, err)
	}
}

func loadCatalog() measurementCatalog {
	interests := make([]string, 128)
	for i := range interests {
		interests[i] = fmt.Sprintf("interest-%02d", i)
	}
	actor := domain.RecommendationProfile{
		User:    domain.User{ID: "u200", Active: true, City: "Казань", Interests: interests},
		CityKey: "казань",
	}
	cities := []string{"Казань", "Москва", "Пермь"}
	users := make([]domain.RecommendationProfile, 100)
	for i := range users {
		tags := slices.Clone(interests)
		for j := range i % 5 {
			tags[j] = fmt.Sprintf("other-%02d", j)
		}
		city := cities[(i+1)%len(cities)]
		users[i] = domain.RecommendationProfile{
			User:    domain.User{ID: fmt.Sprintf("u%d", 201+i), City: city, Interests: tags, Active: true},
			CityKey: strings.ToLower(city),
		}
	}
	return measurementCatalog{actor: actor, users: users, cities: map[string]uint32{"казань": 18, "москва": 25}}
}

type pageSample struct {
	duration time.Duration
	peak     int32
	failed   bool
}

type pageTiming struct {
	p50, p95, throughput float64
	peak                 int32
	failures             int
}

func measurePages(ctx context.Context, service *Service, query feed.Query, clients, requests int) pageTiming {
	samples := make(chan pageSample, requests)
	var group sync.WaitGroup
	start := make(chan struct{})
	for worker := range clients {
		group.Go(func() {
			<-start
			for i := worker; i < requests; i += clients {
				samples <- timePage(ctx, service, query)
			}
		})
	}
	started := time.Now()
	close(start)
	group.Wait()
	elapsed := time.Since(started)
	close(samples)
	return summarizeTimings(samples, requests, elapsed)
}

func timePage(parent context.Context, service *Service, query feed.Query) pageSample {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	before := time.Now()
	page, err := service.Page(ctx, "u200", query)
	return pageSample{duration: time.Since(before), peak: page.FeaturePeak, failed: err != nil || page.Mode != Remote}
}

func summarizeTimings(samples <-chan pageSample, requests int, elapsed time.Duration) pageTiming {
	var report pageTiming
	durations := make([]time.Duration, 0, requests)
	for sample := range samples {
		if sample.failed {
			report.failures++
		}
		report.peak = max(report.peak, sample.peak)
		durations = append(durations, sample.duration)
	}
	slices.Sort(durations)
	report.p50 = float64(durations[(50*requests+99)/100-1]) / float64(time.Millisecond)
	report.p95 = float64(durations[(95*requests+99)/100-1]) / float64(time.Millisecond)
	report.throughput = float64(requests-report.failures) / elapsed.Seconds()
	return report
}
