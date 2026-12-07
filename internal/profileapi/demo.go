package profileapi

import (
	domain "hawaii-linkup/internal/domain/models"
	"hawaii-linkup/internal/repository/memory"
)

// DemoProfiles mirrors the static catalog in fixtures/001_demo.sql and 004_mvp.sql.
func DemoProfiles() ([]domain.User, error) {
	profiles, err := memory.NewDemoStore().ListUsers()
	if err != nil {
		return nil, err
	}
	return append(profiles,
		domain.User{ID: "u10", Name: "Алиса", Age: 24, City: "Казань", Interests: []string{"mvp", "mvp-music", "mvp-travel", "conflict"}, Active: true},
		domain.User{ID: "u11", Name: "Майя", Age: 25, City: "Москва", Interests: []string{"mvp", "mvp-music"}, Active: true},
		domain.User{ID: "u12", Name: "Лев", Age: 27, City: "Москва", Interests: []string{"mvp"}, Active: true},
		domain.User{ID: "u13", Name: "Рита", Age: 26, City: "Казань", Interests: []string{"mvp", "mvp-music", "mvp-travel"}, Active: true},
		domain.User{ID: "u14", Name: "Марк", Age: 25, City: "Казань", Interests: []string{"mvp", "mvp-music", "mvp-travel", "conflict"}, Active: false},
		domain.User{ID: "u15", Name: "Саша", Age: 23, City: "Казань", Interests: []string{"conflict"}, Active: true},
		domain.User{ID: "u16", Name: "Яна", Age: 29, City: "Пермь", Interests: []string{"partial"}, Active: true},
		domain.User{ID: "u17", Name: "Нина", Age: 27, City: "Казань", Interests: []string{"partial"}, Active: true},
	), nil
}
