CREATE TABLE ranking_city_activity (
    city text PRIMARY KEY CHECK (length(btrim(city)) > 0),
    activity integer NOT NULL CHECK (activity BETWEEN 0 AND 100)
);
