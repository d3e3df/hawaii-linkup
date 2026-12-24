package recommendation

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	domain "hawaii-linkup/internal/domain/models"
	"hawaii-linkup/internal/ranking"
	"hawaii-linkup/internal/service/feed"
)

type stubCatalog struct {
	actor     domain.RecommendationProfile
	users     []domain.RecommendationProfile
	batch     map[string]uint32
	batchErr  error
	windowErr error
	asked     []string
}

func (s *stubCatalog) RecommendationWindow(context.Context, string, string, int) (domain.RecommendationProfile, []domain.RecommendationProfile, error) {
	return s.actor, s.users, s.windowErr
}

func (s *stubCatalog) CityActivity(_ context.Context, cities []string) (map[string]uint32, error) {
	s.asked = slices.Clone(cities)
	return s.batch, s.batchErr
}

type rankFunc func(context.Context, []ranking.Feature) ([]string, error)

func (f rankFunc) Rank(ctx context.Context, features []ranking.Feature) ([]string, error) {
	return f(ctx, features)
}

func sampleCatalog() *stubCatalog {
	return &stubCatalog{
		actor: domain.RecommendationProfile{
			User:    domain.User{ID: "u10", Active: true, City: "A", Interests: []string{"rock", "go", " ROCK "}},
			CityKey: "a",
		},
		users: []domain.RecommendationProfile{
			{User: domain.User{ID: "u11", City: "B", Interests: []string{"rock", "Rock"}}, CityKey: "b"},
			{User: domain.User{ID: "u12", City: " b "}, CityKey: "b"},
			{User: domain.User{ID: "u13", City: " a ", Interests: []string{"go", "rock"}}, CityKey: "a"},
		},
		batch: map[string]uint32{"b": 4},
	}
}

func TestRankBeforePaginationSharesCityLookup(t *testing.T) {
	catalog := sampleCatalog()
	ranker := rankFunc(func(ctx context.Context, features []ranking.Feature) ([]string, error) {
		if ctx.Err() != nil {
			t.Fatalf("RPC received canceled worker context: %v", ctx.Err())
		}
		if len(features) != 3 || features[0].SharedInterests != 1 || features[2].SharedInterests != 2 || !features[2].SameCity {
			t.Fatalf("unexpected features: %+v", features)
		}
		return []string{"u13", "u11", "u12"}, nil
	})
	service := NewService(catalog, ranker, 2, time.Second)
	for offset, expected := range map[int][]string{0: {"u13", "u11"}, 2: {"u12"}, 50: {}} {
		for range 2 {
			checkRankedPage(t, service, offset, expected)
		}
	}
	if !slices.Equal(catalog.asked, []string{"b", "a"}) {
		t.Fatalf("batch keys = %v", catalog.asked)
	}
}

func checkRankedPage(t *testing.T, service *Service, offset int, expected []string) {
	t.Helper()
	page, err := service.Page(t.Context(), "u10", feed.Query{Limit: 2, Offset: offset})
	if err != nil || page.Mode != Remote {
		t.Fatalf("Page = %+v, %v", page, err)
	}
	checkCardIDs(t, page, expected)
	checkCityFeatures(t, page, func(card Card) bool { return card.User.ID != "u13" })
}

func TestMalformedAndFailedRPCUseFallback(t *testing.T) {
	for name, ids := range map[string][]string{
		"rpc error": nil, "unknown": {"u13", "u11", "unknown"},
		"duplicate": {"u13", "u11", "u11"}, "missing": {"u13", "u11"},
	} {
		t.Run(name, func(t *testing.T) {
			ranker := rankFunc(func(context.Context, []ranking.Feature) ([]string, error) {
				if ids == nil {
					return nil, errors.New("ranking offline")
				}
				return ids, nil
			})
			catalog := sampleCatalog()
			catalog.batch["a"] = 20
			page, err := NewService(catalog, ranker, 1, time.Second).Page(t.Context(), "u10", feed.Query{Limit: 3})
			if err != nil || page.Mode != Fallback || page.RankErr == nil {
				t.Fatalf("Page = %+v, %v", page, err)
			}
			checkCardIDs(t, page, []string{"u13", "u11", "u12"})
			checkCityFeatures(t, page, func(Card) bool { return true })
		})
	}
}

func checkCityFeatures(t *testing.T, page Page, known func(Card) bool) {
	t.Helper()
	for _, card := range page.Cards {
		if (card.Feature.CityActivity != nil) != known(card) {
			t.Fatalf("wrong optional feature: %+v", card)
		}
	}
}

func TestPartialCatalogAndClientCancellation(t *testing.T) {
	t.Run("entire optional batch", func(t *testing.T) {
		catalog := sampleCatalog()
		catalog.batchErr = errors.New("batch failed")
		ranker := rankFunc(func(_ context.Context, features []ranking.Feature) ([]string, error) {
			return ranking.Order(features), nil
		})
		page, err := NewService(catalog, ranker, 2, time.Second).Page(t.Context(), "u10", feed.Query{Limit: 3})
		if err != nil || page.Mode != Remote || !errors.Is(page.PartialErr, catalog.batchErr) {
			t.Fatalf("Page = %+v, %v", page, err)
		}
		checkCityFeatures(t, page, func(Card) bool { return false })
	})
	t.Run("required catalog", func(t *testing.T) {
		catalog := sampleCatalog()
		catalog.windowErr = errors.New("catalog unavailable")
		_, err := NewService(catalog, nil, 2, time.Second).Page(t.Context(), "u10", feed.Query{Limit: 3})
		if !errors.Is(err, catalog.windowErr) {
			t.Fatalf("catalog error = %v", err)
		}
	})
	t.Run("parent cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ranker := rankFunc(func(rpcCtx context.Context, _ []ranking.Feature) ([]string, error) {
			cancel()
			<-rpcCtx.Done()
			return nil, rpcCtx.Err()
		})
		_, err := NewService(sampleCatalog(), ranker, 2, time.Second).Page(ctx, "u10", feed.Query{Limit: 3})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel error = %v", err)
		}
	})
	t.Run("RPC deadline stays within parent", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		parentDeadline, _ := ctx.Deadline()
		ranker := rankFunc(func(rpcCtx context.Context, _ []ranking.Feature) ([]string, error) {
			deadline, ok := rpcCtx.Deadline()
			if !ok || !deadline.Equal(parentDeadline) {
				t.Fatalf("RPC deadline = %v, want %v", deadline, parentDeadline)
			}
			return nil, errors.New("unavailable")
		})
		page, err := NewService(sampleCatalog(), ranker, 2, time.Hour).Page(ctx, "u10", feed.Query{Limit: 3})
		if err != nil || page.Mode != Fallback {
			t.Fatalf("Page = %+v, %v", page, err)
		}
	})
}

func checkCardIDs(t *testing.T, page Page, expected []string) {
	t.Helper()
	got := make([]string, len(page.Cards))
	for i, card := range page.Cards {
		got[i] = card.User.ID
	}
	if !slices.Equal(got, expected) {
		t.Fatalf("card IDs = %v, want %v", got, expected)
	}
}
