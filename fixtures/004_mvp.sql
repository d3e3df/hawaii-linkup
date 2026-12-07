INSERT INTO users (id, name, age, city, interests, active) VALUES
    ('u10', 'Алиса', 24, 'Казань', ARRAY['mvp', 'mvp-music', 'mvp-travel', 'conflict'], true),
    ('u11', 'Майя', 25, 'Москва', ARRAY['mvp', 'mvp-music'], true),
    ('u12', 'Лев', 27, 'Москва', ARRAY['mvp'], true),
    ('u13', 'Рита', 26, 'Казань', ARRAY['mvp', 'mvp-music', 'mvp-travel'], true),
    ('u14', 'Марк', 25, 'Казань', ARRAY['mvp', 'mvp-music', 'mvp-travel', 'conflict'], false),
    ('u15', 'Саша', 23, 'Казань', ARRAY['conflict'], true),
    ('u16', 'Яна', 29, 'Пермь', ARRAY['partial'], true),
    ('u17', 'Нина', 27, 'Казань', ARRAY['partial'], true)
ON CONFLICT (id) DO NOTHING;

INSERT INTO ranking_city_activity (city, activity) VALUES ('Казань', 18), ('Москва', 25)
ON CONFLICT (city) DO NOTHING;
