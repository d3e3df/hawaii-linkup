package recommendation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	domain "hawaii-linkup/internal/domain/models"
	"hawaii-linkup/internal/ranking"
	"hawaii-linkup/internal/service/feed"
)

var ErrInactiveActor = errors.New("inactive recommendation actor")

type Catalog interface {
	RecommendationWindow(ctx context.Context, actorID, interest string, maxCandidates int) (domain.RecommendationProfile, []domain.RecommendationProfile, error)
	CityActivity(ctx context.Context, cityKeys []string) (map[string]uint32, error)
}

type Ranker interface {
	Rank(ctx context.Context, features []ranking.Feature) ([]string, error)
}

type Mode string

const (
	Remote   Mode = "remote"
	Fallback Mode = "fallback"
	Empty    Mode = "none"
)

type Card struct {
	User    domain.User
	Feature ranking.Feature
}

type Page struct {
	Cards       []Card
	Mode        Mode
	FeaturePeak int32
	PartialErr  error
	RankErr     error
}

type Service struct {
	catalog    Catalog
	ranker     Ranker
	workers    int
	rpcTimeout time.Duration
}

func NewService(catalog Catalog, ranker Ranker, workers int, rpcTimeout time.Duration) *Service {
	return &Service{catalog: catalog, ranker: ranker, workers: workers, rpcTimeout: rpcTimeout}
}

func (s *Service) Page(ctx context.Context, actorID string, query feed.Query) (Page, error) {
	if actorID == "" || query.Limit < 1 || query.Limit > feed.MaxLimit || query.Offset < 0 {
		return Page{}, feed.ErrInvalidRequest
	}
	actor, users, err := s.catalog.RecommendationWindow(ctx, actorID, strings.TrimSpace(query.Interest), ranking.MaxCandidates)
	if err != nil {
		return Page{}, fmt.Errorf("recommendation catalog: %w", err)
	}
	if !actor.Active {
		return Page{}, ErrInactiveActor
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if len(users) == 0 {
		return Page{Cards: []Card{}, Mode: Empty}, nil
	}

	activity, activityErr := s.catalog.CityActivity(ctx, uniqueCityKeys(users))
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if activityErr != nil {
		activity = nil
	}
	features, peak, err := prepareFeatures(ctx, actor, users, activity, s.workers)
	if err != nil {
		return Page{}, err
	}
	ids, mode, reason := s.order(ctx, features)
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	return Page{
		Cards: sliceCards(users, features, ids, query), Mode: mode,
		FeaturePeak: peak, PartialErr: activityErr, RankErr: reason,
	}, nil
}

func (s *Service) order(ctx context.Context, features []ranking.Feature) ([]string, Mode, error) {
	// A worker group owns only feature preparation. The RPC keeps the parent deadline.
	rpcCtx, cancel := context.WithTimeout(ctx, s.rpcTimeout)
	defer cancel()
	ids, err := s.ranker.Rank(rpcCtx, features)
	if err == nil {
		err = ranking.ValidateOrder(features, ids)
	}
	if err != nil {
		return ranking.Order(features), Fallback, err
	}
	return ids, Remote, nil
}

func sliceCards(users []domain.RecommendationProfile, features []ranking.Feature, ids []string, query feed.Query) []Card {
	start := min(query.Offset, len(ids))
	end := start + min(query.Limit, len(ids)-start)
	indexByID := make(map[string]int, len(users))
	for index, user := range users {
		indexByID[user.ID] = index
	}
	cards := make([]Card, 0, end-start)
	for _, id := range ids[start:end] {
		index := indexByID[id]
		cards = append(cards, Card{User: users[index].User, Feature: features[index]})
	}
	return cards
}

func uniqueCityKeys(users []domain.RecommendationProfile) []string {
	keys := make([]string, 0, len(users))
	seen := make(map[string]bool, len(users))
	for _, user := range users {
		if user.CityKey != "" && !seen[user.CityKey] {
			seen[user.CityKey] = true
			keys = append(keys, user.CityKey)
		}
	}
	return keys
}

func prepareFeatures(
	ctx context.Context,
	actor domain.RecommendationProfile,
	users []domain.RecommendationProfile,
	activity map[string]uint32,
	workers int,
) ([]ranking.Feature, int32, error) {
	features := make([]ranking.Feature, len(users))
	interests := interestSet(actor.Interests)
	workers = min(max(workers, 1), len(users))
	var active, peak atomic.Int32
	prepare := func(workCtx context.Context, start, stride int) error {
		for index := start; index < len(users); index += stride {
			if err := workCtx.Err(); err != nil {
				return err
			}
			recordPeak(&peak, active.Add(1))
			features[index] = userFeature(users[index], interests, actor.CityKey, activity)
			active.Add(-1)
		}
		return nil
	}
	if workers <= 1 {
		err := prepare(ctx, 0, 1)
		return features, peak.Load(), err
	}
	group, workerCtx := errgroup.WithContext(ctx)
	for worker := range workers {
		group.Go(func() error { return prepare(workerCtx, worker, workers) })
	}
	err := group.Wait()
	return features, peak.Load(), err
}

func recordPeak(peak *atomic.Int32, current int32) {
	for previous := peak.Load(); current > previous && !peak.CompareAndSwap(previous, current); previous = peak.Load() {
	}
}

func interestSet(interests []string) map[string]bool {
	set := make(map[string]bool, len(interests))
	for _, interest := range interests {
		normalized := normalize(interest)
		if normalized != "" {
			set[normalized] = true
		}
	}
	return set
}

func userFeature(user domain.RecommendationProfile, interests map[string]bool, actorCityKey string, activity map[string]uint32) ranking.Feature {
	feature := ranking.Feature{ID: user.ID, SameCity: actorCityKey == user.CityKey}
	for interest := range interestSet(user.Interests) {
		if interests[interest] {
			feature.SharedInterests++
		}
	}
	if value, ok := activity[user.CityKey]; ok {
		feature.CityActivity = &value
	}
	return feature
}

func normalize(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
