//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"

	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"hawaii-linkup/migrations"
)

const (
	actor    = "u10"
	me       = "/v1/me"
	page     = me + "/recommendations?interest=mvp"
	partial  = me + "/recommendations?interest=partial"
	waitTime = 35 * time.Second
)

type stack struct {
	project          string
	env              []string
	backend, profile string
	client           http.Client
}

func TestLinkUpMVP(t *testing.T) {
	s := startDatabase(t)
	// Later phases rely on the state created by earlier phases.
	phase := func(name string, f func(*testing.T)) {
		if !t.Run(name, f) {
			t.FailNow()
		}
	}
	phase("startup", s.checkStartup)
	s.startServices(t)
	phase("migrations", s.checkMigrations)
	phase("ranking", s.checkRanking)
	phase("new-profile", s.checkNewProfile)
	var target string
	phase("match", func(t *testing.T) { target = s.createMatch(t) })
	phase("recovery", func(t *testing.T) { s.checkRecovery(t, target) })
	phase("block", func(t *testing.T) { s.checkBlock(t, target) })
	phase("withdraw", s.checkWithdraw)
	phase("profiles", s.checkProfiles)
	phase("integration", s.checkIntegration)
}

func startDatabase(t *testing.T) *stack {
	t.Helper()
	t.Chdir("..")
	s := &stack{project: "linkup-e2e-" + strings.ToLower(rand.Text()), client: http.Client{Timeout: 3 * time.Second}}
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "LINKUP_") && !strings.HasPrefix(v, "PROFILE_") && !strings.HasPrefix(v, "COMPOSE_") {
			s.env = append(s.env, v)
		}
	}
	s.env = append(s.env, "COMPOSE_DISABLE_ENV_FILE=1", "LINKUP_HTTP_PORT=0", "LINKUP_PROFILE_PORT=0", "LINKUP_DB_PORT=0")
	t.Logf("%s, %s, project %s, readiness timeout %s", runtime.Version(), s.compose(t, "version"), s.project, waitTime)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := s.runCompose(context.Background(), time.Minute, "", nil, "logs", "--no-color", "--tail", "60")
			t.Log(safeOutput(out))
		}
		out, err := s.runCompose(context.Background(), time.Minute, "", nil, "down", "--volumes", "--remove-orphans")
		if err != nil {
			t.Errorf("compose down: %v: %s", err, safeOutput(out))
		}
	})
	s.compose(t, "config", "--quiet")
	out, err := s.runCompose(t.Context(), 10*time.Minute, "", nil, "build", "backend", "ranking")
	if err != nil {
		t.Fatalf("compose build: %v: %s", err, safeOutput(out))
	}
	s.compose(t, "up", "-d", "--wait", "--wait-timeout", "35", "postgres")
	return s
}

func (s *stack) startServices(t *testing.T) {
	t.Helper()
	s.compose(t, "run", "--rm", "migrate")
	s.compose(t, "up", "-d", "backend")
	s.backend = s.url(t, "backend", "8080")
	s.profile = s.url(t, "profileapi", "8081")
	s.wait(t, s.backend+"/readyz", "", 200, "")
	s.wait(t, s.profile+"/healthz", "", 200, "")
}

func safeOutput(out string) string {
	if strings.Contains(out, "postgres://") || strings.Contains(out, "lr56-test-password") {
		return "[output contains database credentials]"
	}
	return out
}

func (s *stack) runCompose(ctx context.Context, timeout time.Duration, input string, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append([]string{"compose", "-f", "compose.yaml", "-p", s.project}, args...)...) // #nosec G204 -- Compose arguments are built by this test.
	cmd.Env = append(slices.Clone(s.env), env...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return strings.TrimSpace(string(out)), err
}

func (s *stack) compose(t *testing.T, args ...string) string {
	t.Helper()
	out, err := s.runCompose(t.Context(), 90*time.Second, "", nil, args...)
	if err != nil {
		t.Fatalf("compose %s: %v: %s", args[0], err, safeOutput(out))
	}
	return out
}

func (s *stack) url(t *testing.T, service, port string) string {
	t.Helper()
	return "http://" + s.compose(t, "port", service, port)
}

func (s *stack) query(t *testing.T, db, sql string) string {
	t.Helper()
	out, err := s.runCompose(t.Context(), time.Minute, sql, nil, "exec", "-T", "postgres", "psql", "-XAt", "-v", "ON_ERROR_STOP=1", "-U", "linkup", "-d", db)
	if err != nil {
		t.Fatalf("query %s: %v: %s", db, err, out)
	}
	return out
}

func (s *stack) useDatabase(t *testing.T, db string) {
	t.Helper()
	env := []string{"LINKUP_DATABASE_URL=" + dsn("postgres:5432", db)}
	out, err := s.runCompose(t.Context(), time.Minute, "", env, "up", "-d", "--no-deps", "--force-recreate", "profileapi", "backend")
	if err != nil {
		t.Fatalf("recreate profileapi and backend: %v: %s", err, safeOutput(out))
	}
	s.backend = s.url(t, "backend", "8080")
	s.profile = s.url(t, "profileapi", "8081")
	s.wait(t, s.profile+"/healthz", "", 200, "")
}

func dsn(addr, db string) string {
	return "postgres://linkup:linkup@" + addr + "/" + db + "?sslmode=disable"
}

type object map[string]any
type response struct {
	status int
	id     string
	body   object
}

func (s *stack) request(ctx context.Context, method, url, user string, body object) (response, error) {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return response{}, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, &buf)
	if err != nil {
		return response{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.Header.Set("X-Demo-User", user)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return response{}, err
	}
	defer func() { _ = res.Body.Close() }()
	r := response{status: res.StatusCode, id: res.Header.Get("X-Request-ID")}
	if strings.HasPrefix(url, s.backend+"/") && r.id == "" {
		return r, fmt.Errorf("missing request ID for %s", url)
	}
	err = json.NewDecoder(res.Body).Decode(&r.body)
	return r, err
}

func (s *stack) wait(t *testing.T, url, user string, status int, ranking string) response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitTime)
	defer cancel()
	for {
		r, err := s.request(ctx, "GET", url, user, nil)
		if err == nil && r.status == status && (ranking == "" || r.body["ranking"] == ranking) {
			t.Logf("GET %s: HTTP %d [%s]", url, r.status, r.id)
			return r
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s HTTP %d ranking=%q: last response %+v, error %v", url, status, ranking, r, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *stack) call(t *testing.T, method, url, user string, body object, status int) response {
	t.Helper()
	r, err := s.request(t.Context(), method, url, user, body)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %s actor=%s: HTTP %d [%s]", method, url, user, r.status, r.id)
	if r.status != status {
		t.Fatalf("want HTTP %d, got %d: %v", status, r.status, r.body)
	}
	return r
}

func (s *stack) check(t *testing.T, method, path, user string, status int, want object) response {
	t.Helper()
	r := s.call(t, method, s.backend+path, user, nil, status)
	fields(t, r.body, want)
	return r
}

func equal(t *testing.T, label string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %v, want %v", label, got, want)
	}
	t.Logf("%s = %v", label, got)
}

func fields(t *testing.T, got, want object) {
	t.Helper()
	for key, v := range want {
		actual, ok := got[key]
		if !ok {
			t.Fatalf("missing field %q in %v", key, got)
		}
		if n, ok := v.(int); ok {
			v = float64(n)
		} // JSON numbers decode as float64.
		equal(t, key, actual, v)
	}
}

func cards(t *testing.T, r response) []object {
	t.Helper()
	items, ok := r.body["items"].([]any)
	if !ok {
		t.Fatalf("expected items array in %v", r.body)
	}
	result := make([]object, 0, len(items))
	for _, item := range items {
		card, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("invalid card %v", item)
		}
		result = append(result, card)
	}
	return result
}

func ids(t *testing.T, r response) []string {
	t.Helper()
	items := cards(t, r)
	result := make([]string, 0, len(items))
	for _, item := range items {
		id, ok := item["id"].(string)
		if !ok || id == "" {
			t.Fatalf("invalid card ID in %v", item)
		}
		result = append(result, id)
	}
	return result
}

func (s *stack) rec(t *testing.T, path, mode string) response {
	t.Helper()
	return s.wait(t, s.backend+path, actor, 200, mode)
}

func (s *stack) checkStartup(t *testing.T) {
	for _, tc := range []struct{ setting, cause string }{
		{"LINKUP_MAX_ACTIVE=0", "LINKUP_MAX_ACTIVE"}, {"DATABASE_URL=", "DATABASE_URL is empty"},
		{"DATABASE_URL=postgres://linkup:lr56-test-password@postgres:1/linkup?sslmode=disable", "startup ping"},
		{"LINKUP_ADDR=192.0.2.1:8080", "listen"},
	} {
		out, err := s.runCompose(t.Context(), 15*time.Second, "", nil, "run", "--rm", "--no-deps", "-e", tc.setting, "backend")
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || !strings.Contains(out, tc.cause) {
			t.Fatalf("expected startup failure %q, got %v: %s", tc.cause, err, safeOutput(out))
		}
		if safeOutput(out) != out {
			t.Fatal("database credentials in startup output")
		}
		if tc.cause == "listen" {
			var closed []string
			for line := range strings.SplitSeq(out, "\n") {
				if strings.Contains(line, `msg="resource closed"`) {
					_, name, _ := strings.Cut(line, "resource=")
					closed = append(closed, strings.TrimSpace(name))
				}
			}
			equal(t, "cleanup order", closed, []string{"profile_http", "ranking", "postgres"})
		}
	}
}

func (s *stack) checkMigrations(t *testing.T) {
	s.query(t, "linkup", "CREATE DATABASE lr56_empty")
	s.useDatabase(t, "lr56_empty")
	equal(t, "empty database ping", s.query(t, "lr56_empty", "SELECT 1"), "1")
	s.wait(t, s.backend+"/livez", "", 200, "")
	fields(t, s.wait(t, s.backend+"/readyz", "", 503, "").body, object{"code": "database_not_ready"})
	migrate := func(db string) {
		s.compose(t, "run", "--rm", "-e", "DATABASE_URL="+dsn("postgres:5432", db), "migrate", "-fixtures=false")
	}
	migrate("lr56_empty")
	s.wait(t, s.backend+"/readyz", "", 200, "")
	s.query(t, "linkup", "CREATE DATABASE lr56_lr4")
	paths, err := fs.Glob(migrations.FS, "00[1-4]_*.sql")
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "LR4 migrations", len(paths), 4)
	names := make([]string, 0, len(paths))
	for _, p := range paths {
		sql, err := migrations.FS.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		s.query(t, "lr56_lr4", string(sql))
		names = append(names, "('"+p+"')")
	}
	s.query(t, "lr56_lr4", `CREATE TABLE schema_migrations(name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now());
 INSERT INTO schema_migrations(name) VALUES `+strings.Join(names, ",")+`;
 INSERT INTO users(id,name,age,city,interests,active,version) VALUES ('u800','LR4 profile',25,'Kazan',ARRAY['music'],true,3);`)
	s.query(t, "linkup", "CREATE DATABASE lr56_lr4_copy TEMPLATE lr56_lr4")
	migrate("lr56_lr4_copy")
	s.useDatabase(t, "lr56_lr4_copy")
	s.wait(t, s.backend+"/readyz", "", 200, "")
	s.check(t, "GET", "/v1/profiles/u800", "u800", 200, object{"id": "u800", "name": "LR4 profile", "version": 3})
	equal(t, "upgraded migrations", s.query(t, "lr56_lr4_copy", "SELECT count(*) FROM schema_migrations"), "5")
	s.useDatabase(t, "linkup")
	s.wait(t, s.backend+"/readyz", "", 200, "")
}

func (s *stack) checkRanking(t *testing.T) {
	first := s.rec(t, page, "remote")
	equal(t, "ranked IDs", ids(t, first), []string{"u13", "u11", "u12"})
	for _, card := range cards(t, first) {
		fields(t, card, object{"partial": false})
	}
	optional := cards(t, s.rec(t, partial, "remote"))
	want := map[string]object{"u17": {"partial": false, "city_activity": 18}, "u16": {"partial": true, "city_activity": nil}}
	for _, card := range optional {
		id, _ := card["id"].(string)
		expected, ok := want[id]
		if !ok {
			t.Fatalf("unexpected partial card %v", card)
		}
		fields(t, card, expected)
		delete(want, id)
	}
	if len(want) > 0 {
		t.Fatalf("missing cards %v", want)
	}
	s.compose(t, "stop", "ranking")
	s.wait(t, s.backend+"/readyz", "", 200, "")
	equal(t, "fallback cards", cards(t, s.rec(t, page, "fallback")), cards(t, first))
	s.compose(t, "start", "ranking")
	equal(t, "recovered cards", cards(t, s.rec(t, page, "remote")), cards(t, first))
}

func (s *stack) checkNewProfile(t *testing.T) {
	const user, target = "u1", "u901"
	profileURL := s.profile + "/v1/profiles/" + target
	like := me + "/likes/" + target
	s.call(t, "GET", profileURL, "", nil, 404)
	s.check(t, "PUT", like, user, 404, object{"code": "target_not_found"})

	s.query(t, "linkup", `
		INSERT INTO users (id, name, age, city, interests, active)
		VALUES ('u901', 'New profile', 25, 'Казань', ARRAY['new-profile-test'], true);
	`)
	fields(t, s.call(t, "GET", profileURL, "", nil, 200).body, object{"id": target, "name": "New profile", "active": true})
	cards := s.check(t, "GET", me+"/recommendations?interest=new-profile-test", user, 200, nil)
	equal(t, "new profile in recommendations", ids(t, cards), []string{target})
	s.check(t, "PUT", like, user, 200, object{"outcome": "pending", "changed": true, "likes": 1})
	s.checkRows(t, "reactions", user, target, 1)
}

func (s *stack) checkRows(t *testing.T, table, a, b string, n int) {
	t.Helper()
	// IDs come from previously asserted fixture pages. Pass them as psql variables.
	sql := "SELECT count(*) FROM matches WHERE (low_id,high_id)=(least(:'a',:'b'),greatest(:'a',:'b'));"
	if table == "reactions" {
		sql = "SELECT count(*) FROM reactions WHERE (actor_id,target_id) IN ((:'a',:'b'),(:'b',:'a'));"
	}
	out, err := s.runCompose(t.Context(), time.Minute, sql, nil, "exec", "-T", "postgres", "psql", "-XAt", "-v", "ON_ERROR_STOP=1", "-v", "a="+a, "-v", "b="+b, "-U", "linkup", "-d", "linkup")
	if err != nil {
		t.Fatalf("count %s: %v: %s", table, err, out)
	}
	equal(t, table+" rows", out, strconv.Itoa(n))
}

func (s *stack) pair(t *testing.T, target string, matched bool) {
	t.Helper()
	s.check(t, "GET", me+"/pairs/"+target, actor, 200, object{"target_id": target, "liked_by_me": true, "liked_me": true, "likes": 2, "matched": matched})
}

func (s *stack) createMatch(t *testing.T) string {
	first := ids(t, s.rec(t, page+"&limit=2&offset=0", "remote"))
	equal(t, "page one", first, []string{"u13", "u11"})
	equal(t, "page two", ids(t, s.rec(t, page+"&limit=2&offset=2", "remote")), []string{"u12"})
	equal(t, "repeated page", ids(t, s.rec(t, page+"&limit=2", "remote")), first)
	equal(t, "discovery", ids(t, s.check(t, "GET", me+"/discovery?interest=mvp&limit=2", actor, 200, nil)), []string{"u11", "u12"})
	equal(t, "LR4 discovery", ids(t, s.check(t, "GET", me+"/discovery?interest=travel&limit=2&offset=0", "u3", 200, nil)), []string{"u1", "u6"})
	target := first[0]
	pair, like := me+"/pairs/"+target, me+"/likes/"+target
	s.check(t, "GET", pair, actor, 200, object{"target_id": target, "likes": 0, "matched": false})
	s.check(t, "PUT", like, actor, 200, object{"outcome": "pending", "changed": true, "likes": 1, "matched": false, "matched_now": false})
	s.check(t, "GET", pair, actor, 200, object{"liked_by_me": true, "liked_me": false, "likes": 1, "matched": false})
	s.check(t, "PUT", like, actor, 200, object{"outcome": "pending", "changed": false, "likes": 1, "matched_now": false})
	s.check(t, "PUT", me+"/likes/"+actor, target, 200, object{"outcome": "match", "changed": true, "likes": 2, "matched": true, "matched_now": true})
	s.pair(t, target, true)
	s.check(t, "GET", pair, "u11", 200, object{"likes": 0, "matched": false})
	s.checkRows(t, "matches", actor, target, 1)
	equal(t, "page after Like", ids(t, s.rec(t, page+"&limit=2", "remote")), []string{"u11", "u12"})
	equal(t, "second page after Like", ids(t, s.rec(t, page+"&limit=2&offset=2", "remote")), []string{})
	return target
}

func (s *stack) checkRecovery(t *testing.T, target string) {
	s.useDatabase(t, "linkup")
	s.wait(t, s.backend+"/readyz", "", 200, "")
	s.pair(t, target, true)
	like := me + "/likes/" + target
	unchanged := object{"changed": false, "likes": 2, "matched": true}
	s.check(t, "PUT", like, actor, 200, unchanged)
	s.compose(t, "stop", "postgres")
	s.check(t, "GET", "/livez", "", 200, nil)
	fields(t, s.wait(t, s.backend+"/readyz", "", 503, "").body, object{"code": "database_not_ready"})
	failed := s.check(t, "PUT", like, actor, 503, object{"code": "database_not_ready"})
	logs := s.compose(t, "logs", "--no-color", "backend")
	found := slices.ContainsFunc(strings.Split(logs, "\n"), func(line string) bool {
		return strings.Contains(line, "request_id="+failed.id) && strings.Contains(line, "status=503")
	})
	equal(t, "503 logged for "+failed.id, found, true)
	s.compose(t, "start", "postgres")
	s.wait(t, s.backend+"/readyz", "", 200, "")
	s.check(t, "PUT", like, actor, 200, unchanged)
}

func (s *stack) checkBlock(t *testing.T, target string) {
	block := me + "/blocks/" + target
	s.check(t, "PUT", block, actor, 200, object{"changed": true, "blocked": true, "match_deactivated": true})
	s.check(t, "PUT", block, actor, 200, object{"changed": false, "blocked": true, "match_deactivated": false})
	s.pair(t, target, false)
	s.checkRows(t, "matches", actor, target, 1)
	path := me + "/recommendations?interest=conflict"
	candidates := ids(t, s.rec(t, path, "remote"))
	equal(t, "stale candidate", candidates, []string{"u15"})
	stale := candidates[0]
	s.check(t, "PUT", me+"/blocks/"+actor, stale, 200, object{"changed": true, "blocked": true})
	s.check(t, "PUT", me+"/likes/"+stale, actor, 409, object{"code": "blocked"})
	s.check(t, "GET", me+"/pairs/"+stale, actor, 200, object{"likes": 0, "liked_by_me": false, "liked_me": false, "matched": false})
	s.checkRows(t, "reactions", actor, stale, 0)
	s.checkRows(t, "matches", actor, stale, 0)
	equal(t, "blocked candidate excluded", ids(t, s.rec(t, path, "none")), []string{})
	equal(t, "previous match excluded", ids(t, s.rec(t, page, "remote")), []string{"u11", "u12"})
}

func (s *stack) checkWithdraw(t *testing.T) {
	const user = "u16"
	candidates := ids(t, s.check(t, "GET", partial, user, 200, nil))
	equal(t, "withdraw candidates", candidates, []string{"u17"})
	target := candidates[0]
	like := me + "/likes/" + target
	s.check(t, "PUT", like, user, 200, object{"outcome": "pending", "changed": true})
	s.check(t, "PUT", me+"/likes/"+user, target, 200, object{"matched_now": true})
	s.check(t, "DELETE", like, user, 200, object{"changed": true, "likes": 1, "matched": false, "match_deactivated": true})
	s.check(t, "GET", me+"/pairs/"+target, user, 200, object{"liked_by_me": false, "liked_me": true, "likes": 1, "matched": false})
	s.checkRows(t, "reactions", user, target, 1)
	s.check(t, "DELETE", like, user, 200, object{"changed": false, "likes": 1, "match_deactivated": false})
	equal(t, "withdrawn profile visible", ids(t, s.check(t, "GET", partial, user, 200, nil)), []string{target})
	s.check(t, "PUT", like, user, 200, object{"changed": true, "likes": 2, "matched": true, "matched_now": true})
	s.checkRows(t, "matches", user, target, 1)
}

func (s *stack) checkProfiles(t *testing.T) {
	like := me + "/likes/u12"
	for _, tc := range []struct {
		mode   string
		status int
		code   string
	}{
		{"missing", 404, "target_not_found"}, {"error", 502, "profile_unavailable"}, {"slow", 504, "profile_timeout"}, {"large", 502, "profile_response_too_large"},
	} {
		s.call(t, "PUT", s.profile+"/_admin/mode/"+tc.mode, "", nil, 200)
		s.check(t, "PUT", like, actor, tc.status, object{"code": tc.code})
		s.check(t, "GET", me+"/pairs/u12", actor, 200, object{"likes": 0})
	}
	s.call(t, "PUT", s.profile+"/_admin/mode/ok", "", nil, 200)
	s.check(t, "PUT", like, actor, 200, object{"changed": true, "likes": 1})
	s.check(t, "PUT", like, actor, 200, object{"changed": false, "likes": 1})
	s.check(t, "GET", page+"&limit=0", actor, 400, object{"code": "invalid_query"})
	s.check(t, "GET", page, "", 400, object{"code": "invalid_identity"})
	path := "/v1/profiles/u11"
	update := s.check(t, "GET", path, "u11", 200, nil).body
	version, ok := update["version"].(float64)
	if !ok {
		t.Fatalf("missing profile version: %v", update)
	}
	delete(update, "id")
	update["name"] = "Updated by u11"
	fields(t, s.call(t, "PUT", s.backend+path, actor, update, 403).body, object{"code": "profile_forbidden"})
	saved := object{"name": update["name"], "version": version + 1}
	fields(t, s.call(t, "PUT", s.backend+path, "u11", update, 200).body, saved)
	update["name"] = "Rejected stale edit"
	fields(t, s.call(t, "PUT", s.backend+path, "u11", update, 409).body, object{"code": "version_conflict"})
	s.check(t, "GET", path, "u11", 200, saved)
}

func (s *stack) checkIntegration(t *testing.T) {
	addr := s.compose(t, "port", "postgres", "5432")
	for _, flags := range [][]string{nil, {"-race"}} {
		args := append([]string{"test", "-tags=integration", "-count=1"}, flags...)
		cmd := exec.CommandContext(t.Context(), "go", append(args, "./...")...) // #nosec G204 -- Flags and package pattern are fixed by the test.
		cmd.Env = append(slices.Clone(s.env), "TEST_DATABASE_URL="+dsn(addr, "linkup"))
		out, err := cmd.CombinedOutput()
		t.Log(safeOutput(string(out)))
		if err != nil {
			t.Fatalf("go %v: %v", args, err)
		}
	}
}
