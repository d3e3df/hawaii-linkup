package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"hawaii-linkup/internal/service/feed"
	"hawaii-linkup/internal/service/recommendation"
)

type RecommendationService interface {
	Page(context.Context, string, feed.Query) (recommendation.Page, error)
}

type recommendationCard struct {
	userResponse
	SharedInterests uint32  `json:"shared_interests"`
	SameCity        bool    `json:"same_city"`
	CityActivity    *uint32 `json:"city_activity"`
	Partial         bool    `json:"partial"`
}

type recommendationResponse struct {
	Items   []recommendationCard `json:"items"`
	Limit   int                  `json:"limit"`
	Offset  int                  `json:"offset"`
	Ranking recommendation.Mode  `json:"ranking"`
}

func WithRecommendations(service RecommendationService, budget time.Duration) Option {
	return func(h *Handler) {
		h.recommendations = service
		h.requestBudget = budget
	}
}

func (h *Handler) recommend(w http.ResponseWriter, r *http.Request) {
	if rejectBody(r) != nil {
		h.writeErrorCode(w, http.StatusBadRequest, "body_not_allowed", "Тело запроса запрещено")
		return
	}
	query, err := parseQuery(r.URL.RawQuery, "interest", "limit", "offset")
	if err != nil {
		h.writeErrorCode(w, http.StatusBadRequest, "invalid_query", "Некорректные query-параметры")
		return
	}
	interest, limit, offset, err := parsePagination(query)
	if err != nil {
		h.writeErrorCode(w, http.StatusBadRequest, "invalid_query", "Некорректные limit или offset")
		return
	}
	ctx := r.Context()
	if h.runtime.Acquire == nil && h.requestBudget > 0 {
		bounded, cancel := context.WithTimeout(ctx, h.requestBudget)
		defer cancel()
		ctx = bounded
	}
	page, err := h.recommendations.Page(ctx, actorID(ctx), feed.Query{Interest: interest, Limit: limit, Offset: offset})
	if err != nil {
		h.writeError(w, r, requestError(ctx, err))
		return
	}
	h.logRecommendation(ctx, page)
	items := make([]recommendationCard, 0, len(page.Cards))
	for _, card := range page.Cards {
		user, feature := card.User, card.Feature
		items = append(items, recommendationCard{
			userResponse:    userResponse{ID: user.ID, Name: user.Name, Age: user.Age, City: user.City, Interests: user.Interests},
			SharedInterests: feature.SharedInterests,
			SameCity:        feature.SameCity,
			CityActivity:    feature.CityActivity,
			Partial:         feature.CityActivity == nil,
		})
	}
	writeJSON(w, http.StatusOK, recommendationResponse{Items: items, Limit: limit, Offset: offset, Ranking: page.Mode})
}

var errRequestDeadline = errors.New("request budget exhausted")

func requestError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.Join(errRequestDeadline, err)
	}
	return err
}

func (h *Handler) logRecommendation(ctx context.Context, page recommendation.Page) {
	id := requestID(ctx)
	if page.PartialErr != nil {
		h.logger.Warn("optional city activity unavailable", "request_id", id, "error", page.PartialErr)
	}
	if page.RankErr != nil {
		h.logger.Warn("local ranking fallback", "request_id", id, "error", page.RankErr)
	}
	h.logger.Debug("recommendations prepared", "request_id", id, "feature_peak", page.FeaturePeak, "ranking", page.Mode)
}
