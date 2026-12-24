//go:build integration

package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"hawaii-linkup/fixtures"
	"hawaii-linkup/internal/ranking"
	"hawaii-linkup/internal/service/feed"
	"hawaii-linkup/internal/service/recommendation"
	"hawaii-linkup/migrations"
)

type recordedRanking struct {
	ids []string
}

func (r *recordedRanking) Rank(_ context.Context, features []ranking.Feature) ([]string, error) {
	r.ids = r.ids[:0]
	for _, feature := range features {
		r.ids = append(r.ids, feature.ID)
	}
	return ranking.Order(features), nil
}

func TestRecommendationSQLWindowExcludesBeforeRPC(t *testing.T) {
	pool := newIntegrationPool(t)
	ctx := t.Context()
	if err := Migrate(ctx, pool, migrations.FS, fixtures.FS, true); err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool)
	rpc := new(recordedRanking)
	service := recommendation.NewService(store, rpc, 2, time.Second)
	query := feed.Query{Interest: "MVP", Limit: 2}
	page, err := service.Page(ctx, "u10", query)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rpc.ids, []string{"u11", "u12", "u13"}) {
		t.Fatalf("RPC got %v, want u11 u12 u13. Inactive u14 must be excluded.", rpc.ids)
	}
	if len(page.Cards) != 2 || page.Cards[0].User.ID != "u13" || page.Cards[1].User.ID != "u11" {
		t.Fatalf("unexpected page: %+v", page)
	}
	_, window, err := store.RecommendationWindow(ctx, "u10", "mvp", 2)
	if err != nil || len(window) != 2 || window[0].ID != "u11" || window[1].ID != "u12" {
		t.Fatalf("bounded candidate window = %+v, %v", window, err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO blocks (blocker_id, blocked_id) VALUES ('u11','u10'); INSERT INTO reactions (actor_id, target_id) VALUES ('u10','u13')"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Page(ctx, "u10", query); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rpc.ids, []string{"u12"}) {
		t.Fatalf("RPC after block and like = %v", rpc.ids)
	}
}

func TestRecommendationUsesCityKeyForActivity(t *testing.T) {
	pool := newIntegrationPool(t)
	ctx := t.Context()
	if err := Migrate(ctx, pool, migrations.FS, fixtures.FS, true); err != nil {
		t.Fatal(err)
	}
	const paddedCity = "\tМОСКВА\u00a0"
	if _, err := pool.Exec(ctx, `
		UPDATE users
		SET city = CASE id WHEN 'u10' THEN 'Москва' WHEN 'u11' THEN 'москва' ELSE $1 END
		WHERE id IN ('u10', 'u11', 'u12')`, paddedCity); err != nil {
		t.Fatal(err)
	}

	store := NewStore(pool)
	service := recommendation.NewService(store, new(recordedRanking), 2, time.Second)
	page, err := service.Page(ctx, "u10", feed.Query{Interest: "mvp", Limit: 3})
	if err != nil || page.PartialErr != nil || len(page.Cards) != 3 {
		t.Fatalf("Page = %+v, %v", page, err)
	}
	wantCities := map[string]string{"u11": "москва", "u12": paddedCity, "u13": "Казань"}
	for _, card := range page.Cards {
		wantActivity := uint32(25)
		wantSameCity := card.User.ID != "u13"
		if !wantSameCity {
			wantActivity = 18
		}
		if card.User.City != wantCities[card.User.ID] || card.Feature.SameCity != wantSameCity ||
			card.Feature.CityActivity == nil || *card.Feature.CityActivity != wantActivity {
			t.Errorf("unexpected city feature: %+v", card)
		}
	}

	if _, err := pool.Exec(ctx, `INSERT INTO ranking_city_activity (city, activity) VALUES (' москва ', 30)`); err != nil {
		t.Fatal(err)
	}
	activity, err := store.CityActivity(ctx, []string{"москва", "казань"})
	if err != nil || len(activity) != 1 || activity["казань"] != 18 {
		t.Fatalf("CityActivity = %v, %v", activity, err)
	}
}
