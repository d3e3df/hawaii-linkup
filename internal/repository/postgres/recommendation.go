package postgres

import (
	"context"
	"fmt"

	domainerrors "hawaii-linkup/internal/domain/errors"
	domain "hawaii-linkup/internal/domain/models"
)

func (s *Store) RecommendationWindow(ctx context.Context, actorID, interest string, maxCandidates int) (domain.User, []domain.User, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.active, a.city, a.interests,
		       coalesce(c.id, ''), coalesce(c.name, ''), coalesce(c.age, 0),
		       coalesce(c.city, ''), coalesce(c.interests, ARRAY[]::text[])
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
	`, actorID, interest, maxCandidates)
	if err != nil {
		return domain.User{}, nil, fmt.Errorf("query recommendation window: %w", databaseError(err))
	}
	defer rows.Close()

	actor := domain.User{ID: actorID}
	found := false
	candidates := make([]domain.User, 0, maxCandidates)
	for rows.Next() {
		found = true
		user := domain.User{Active: true}
		if err := rows.Scan(&actor.Active, &actor.City, &actor.Interests,
			&user.ID, &user.Name, &user.Age, &user.City, &user.Interests,
		); err != nil {
			return domain.User{}, nil, fmt.Errorf("scan recommendation window: %w", databaseError(err))
		}
		if user.ID != "" {
			candidates = append(candidates, user)
		}
	}
	if err := rows.Err(); err != nil {
		return domain.User{}, nil, fmt.Errorf("read recommendation window: %w", databaseError(err))
	}
	if !found {
		return domain.User{}, nil, domainerrors.ErrNotFound
	}
	return actor, candidates, nil
}

func (s *Store) CityActivity(ctx context.Context, cities []string) (map[string]uint32, error) {
	rows, err := s.pool.Query(ctx, "SELECT city, activity FROM ranking_city_activity WHERE city = ANY($1)", cities)
	if err != nil {
		return nil, fmt.Errorf("query city activity: %w", databaseError(err))
	}
	defer rows.Close()
	result := make(map[string]uint32, len(cities))
	for rows.Next() {
		var city string
		var activity uint32
		if err := rows.Scan(&city, &activity); err != nil {
			return nil, fmt.Errorf("scan city activity: %w", databaseError(err))
		}
		result[city] = activity
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read city activity: %w", databaseError(err))
	}
	return result, nil
}
