package postgres

import (
	"context"
	"fmt"

	domainerrors "hawaii-linkup/internal/domain/errors"
	domain "hawaii-linkup/internal/domain/models"
)

const cityWhitespace = "\t\n\v\f\r \u0085\u00a0\u1680" +
	"\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a" +
	"\u2028\u2029\u202f\u205f\u3000"

func cityKeySQL(column, whitespaceParam string) string {
	return `lower(btrim(` + column + `, ` + whitespaceParam + `) COLLATE "und-x-icu") COLLATE "C"`
}

var recommendationWindowSQL = fmt.Sprintf(`
		SELECT a.active, a.city, %s, a.interests,
		       coalesce(c.id, ''), coalesce(c.name, ''), coalesce(c.age, 0),
		       coalesce(c.city, ''), coalesce(%s, ''), coalesce(c.interests, ARRAY[]::text[])
		FROM users a
		LEFT JOIN LATERAL (
		    SELECT u.id, u.name, u.age, u.city, u.interests
		    FROM users u
		    WHERE a.active AND u.active AND u.id <> a.id
		      AND ($2 = '' OR EXISTS (
		          SELECT 1 FROM unnest(u.interests) AS v(interest)
		          WHERE lower(btrim(v.interest)) = lower($2)
		      ))
		      AND NOT EXISTS (
		          SELECT 1 FROM blocks b
		          WHERE (b.blocker_id = a.id AND b.blocked_id = u.id)
		             OR (b.blocker_id = u.id AND b.blocked_id = a.id)
		      )
		      AND NOT EXISTS (
		          SELECT 1 FROM reactions r WHERE r.actor_id = a.id AND r.target_id = u.id
		      )
		    ORDER BY u.id COLLATE "C"
		    LIMIT $3
		) c ON true
		WHERE a.id = $1
		ORDER BY c.id COLLATE "C"
	`, cityKeySQL("a.city", "$4"), cityKeySQL("c.city", "$4"))

func (s *Store) RecommendationWindow(ctx context.Context, actorID, interest string, maxCandidates int) (domain.RecommendationProfile, []domain.RecommendationProfile, error) {
	rows, err := s.pool.Query(ctx, recommendationWindowSQL, actorID, interest, maxCandidates, cityWhitespace)
	if err != nil {
		return domain.RecommendationProfile{}, nil, fmt.Errorf("query recommendation window: %w", databaseError(err))
	}
	defer rows.Close()

	actor := domain.RecommendationProfile{User: domain.User{ID: actorID}}
	found := false
	candidates := make([]domain.RecommendationProfile, 0, maxCandidates)
	for rows.Next() {
		found = true
		user := domain.RecommendationProfile{User: domain.User{Active: true}}
		if err := rows.Scan(&actor.Active, &actor.City, &actor.CityKey, &actor.Interests,
			&user.ID, &user.Name, &user.Age, &user.City, &user.CityKey, &user.Interests,
		); err != nil {
			return domain.RecommendationProfile{}, nil, fmt.Errorf("scan recommendation window: %w", databaseError(err))
		}
		if user.ID != "" {
			candidates = append(candidates, user)
		}
	}
	if err := rows.Err(); err != nil {
		return domain.RecommendationProfile{}, nil, fmt.Errorf("read recommendation window: %w", databaseError(err))
	}
	if !found {
		return domain.RecommendationProfile{}, nil, domainerrors.ErrNotFound
	}
	return actor, candidates, nil
}

var cityActivitySQL = fmt.Sprintf(`
	SELECT city_key, min(activity)
	FROM (SELECT %s AS city_key, activity FROM ranking_city_activity) AS signals
	WHERE city_key = ANY($1)
	GROUP BY city_key
	HAVING min(activity) = max(activity)
`, cityKeySQL("city", "$2"))

func (s *Store) CityActivity(ctx context.Context, cityKeys []string) (map[string]uint32, error) {
	rows, err := s.pool.Query(ctx, cityActivitySQL, cityKeys, cityWhitespace)
	if err != nil {
		return nil, fmt.Errorf("query city activity: %w", databaseError(err))
	}
	defer rows.Close()
	result := make(map[string]uint32, len(cityKeys))
	for rows.Next() {
		var cityKey string
		var activity uint32
		if err := rows.Scan(&cityKey, &activity); err != nil {
			return nil, fmt.Errorf("scan city activity: %w", databaseError(err))
		}
		result[cityKey] = activity
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read city activity: %w", databaseError(err))
	}
	return result, nil
}
